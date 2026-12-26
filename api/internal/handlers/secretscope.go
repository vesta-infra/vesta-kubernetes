package handlers

import (
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/middleware"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/rbac"
)

// Who may see and use a stored credential.
//
// Registry credentials were instance-wide with no scoping at all: every developer could
// list, use and delete every credential on the instance. Making them project-scoped outright
// would have been a breaking change -- every credential that exists today is unscoped, and
// reclassifying them would cut apps off from the credentials they already pull with.
//
// So scope is a field with a backwards-compatible default. An existing credential has no
// scope and stays global; an instance that wants isolation sets a platform default, which
// applies to NEW secrets only and never reclassifies what is already there.

const (
	SecretScopeGlobal  = "global"
	SecretScopeProject = "project"
)

// ResolveSecretScope decides a secret's effective scope.
//
// The secret's own value wins, then the platform default, then global. Anything
// unrecognised resolves to global rather than being guessed at: a typo in platform config
// must not silently hide credentials that apps depend on.
func ResolveSecretScope(specScope, platformDefault string) string {
	for _, candidate := range []string{specScope, platformDefault} {
		if candidate == SecretScopeProject {
			return SecretScopeProject
		}
		if candidate == SecretScopeGlobal {
			return SecretScopeGlobal
		}
	}
	return SecretScopeGlobal
}

// CanAccessSecret reports whether a caller may act on a credential.
//
// role is the caller's effective role in the secret's project, already resolved. Global
// secrets are allowed through on the strength of the route's own gate, which is what every
// caller got before scoping existed.
func CanAccessSecret(scope, secretProject, role string, action rbac.Action) bool {
	if scope != SecretScopeProject {
		return true
	}
	if secretProject == "" {
		// Project-scoped and naming no project: there is no membership to check, so there
		// is no way to establish access. Fails closed. The API refuses to create this
		// shape, so reaching it means the object was written directly.
		return false
	}
	return rbac.Can(role, action)
}

// secretScopeOf reads the scope and project off a loaded VestaSecret, resolving the platform
// default. Returns the effective scope and the project it belongs to.
func (h *Handler) secretScopeOf(c *gin.Context, spec map[string]interface{}) (scope, project string) {
	return ResolveSecretScope(
		getNestedString(spec, "scope"),
		h.defaultSecretScope(c),
	), getNestedString(spec, "project")
}

// mayAccessSecret is the check the handlers call: resolve the caller's role in the secret's
// project and decide.
func (h *Handler) mayAccessSecret(c *gin.Context, spec map[string]interface{}, action rbac.Action) bool {
	scope, project := h.secretScopeOf(c, spec)
	if scope != SecretScopeProject {
		return true
	}
	role := middleware.EffectiveRoleFor(c, h.DB, project, "")
	return CanAccessSecret(scope, project, role, action)
}

// defaultSecretScope reads the platform default. A missing or unreadable config means
// global, which is the behaviour every install had before this existed.
func (h *Handler) defaultSecretScope(c *gin.Context) string {
	cfg, err := h.K8s.GetClusterResource(c.Request.Context(), k8s.VestaConfigGVR, vestaConfigName)
	if err != nil {
		return SecretScopeGlobal
	}
	spec, _, _ := unstructuredNestedMap(cfg.Object, "spec")
	security, _, _ := unstructuredNestedMap(spec, "security")
	return ResolveSecretScope("", getNestedString(security, "defaultSecretScope"))
}

// The /secrets routes name a secret and not its project, so no gate on the route can check
// access. It is checked here, on the secret itself, with the same rules as the routes that
// do name a project.

func isRegistrySecret(o *unstructured.Unstructured) bool {
	return o.GetNamespace() == vestaSystemNS && o.GetLabels()["kubernetes.getvesta.sh/type"] == "registry"
}

// secretAccess answers whether the caller may act on secrets, looking up each role once.
type secretAccess struct {
	h     *Handler
	c     *gin.Context
	roles map[string]string
}

func (h *Handler) newSecretAccess(c *gin.Context) *secretAccess {
	return &secretAccess{h: h, c: c, roles: map[string]string{}}
}

// may reports whether the caller may act on a secret. For anything but a registry credential
// even seeing it needs access to secrets, as it does on the routes of an app or project.
func (a *secretAccess) may(o *unstructured.Unstructured, action rbac.Action) bool {
	spec, _, _ := unstructuredNestedMap(o.Object, "spec")
	if isRegistrySecret(o) {
		return a.h.mayAccessSecret(a.c, spec, action)
	}
	if a.c.GetString("role") == rbac.RoleAdmin {
		return true
	}
	project := o.GetLabels()["kubernetes.getvesta.sh/project"]
	if project == "" {
		project = getNestedString(spec, "project")
	}
	env, inProject := strings.CutPrefix(o.GetNamespace(), project+"-")
	if project == "" || !inProject {
		return false // nothing to check a role against
	}
	if o.GetLabels()["kubernetes.getvesta.sh/shared"] == "true" {
		env = "" // a shared secret is the project's, whichever environment its copy is in
	}
	key := project + "/" + env
	role, known := a.roles[key]
	if !known {
		role = middleware.EffectiveRoleFor(a.c, a.h.DB, project, env)
		a.roles[key] = role
	}
	return rbac.Can(role, rbac.ActionSecrets)
}

// addressedSecret finds the secret a request means, or answers the request and returns false.
//
// Names repeat: an app has a secret of the same name in every environment. Taking the first
// match could change dev when prod was meant, so an ambiguous name needs ?namespace=.
//
// A secret the caller may not touch is reported as missing, so its name is not confirmed.
func (h *Handler) addressedSecret(c *gin.Context, name string) (*unstructured.Unstructured, bool) {
	list, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaSecretGVR, c.Query("namespace"), "")
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return nil, false
	}
	access := h.newSecretAccess(c)
	var found []*unstructured.Unstructured
	var namespaces []string
	for i := range list.Items {
		o := &list.Items[i]
		if o.GetName() == name && access.may(o, rbac.ActionSecrets) {
			found = append(found, o)
			namespaces = append(namespaces, o.GetNamespace())
		}
	}
	switch len(found) {
	case 0:
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "secret not found"})
		return nil, false
	case 1:
		return found[0], true
	}
	sort.Strings(namespaces)
	c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409,
		Message: "there is a secret called " + name + " in " + strings.Join(namespaces, ", ") + ": say which with ?namespace="})
	return nil, false
}
