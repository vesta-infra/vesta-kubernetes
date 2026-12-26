package handlers

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/middleware"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/rbac"
)

// roleAllowsIn reports whether the caller may act in an environment named in the request
// body. The route's gate cannot read the body, so it only checked the project, and a role in
// one environment can be lower than that: maintainer here, viewer on production.
func (h *Handler) roleAllowsIn(c *gin.Context, project, environment string, action rbac.Action) bool {
	return rbac.Can(middleware.EffectiveRoleFor(c, h.DB, project, environment), action)
}

func environmentRefusal(project, environment string, action rbac.Action) string {
	return "insufficient permissions: this needs " + rbac.RequiredRole(action) + " on " + project + "/" + environment
}

// refusedIn answers a request that roleAllowsIn turns down, and reports whether it did.
func (h *Handler) refusedIn(c *gin.Context, project, environment string, action rbac.Action) bool {
	if h.roleAllowsIn(c, project, environment, action) {
		return false
	}
	c.JSON(http.StatusForbidden, models.ErrorResponse{Code: 403, Message: environmentRefusal(project, environment, action)})
	return true
}

// checkEnvironments refuses an action that reaches an environment the caller may not act in.
// environments are the ones it names. Naming none means every one the project has, which is
// how apps, add-ons and secret bindings say it.
func (h *Handler) checkEnvironments(c *gin.Context, project string, environments []string, action rbac.Action) error {
	if len(environments) == 0 {
		record, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaProjectGVR, vestaSystemNS, project)
		if err != nil && !errors.IsNotFound(err) {
			return err
		}
		if err == nil {
			spec, _, _ := unstructuredNestedMap(record.Object, "spec")
			environments = specEnvironmentNames(spec)
		}
	}
	for _, environment := range environments {
		if !h.roleAllowsIn(c, project, environment, action) {
			return errRefused{http.StatusForbidden, environmentRefusal(project, environment, action)}
		}
	}
	return nil
}

// checkReserved refuses to give a project an environment that would run in a namespace
// belonging to the cluster or to Vesta. It applies to administrators as well.
func checkReserved(project string, environments ...string) error {
	for _, environment := range environments {
		if rbac.ReservedEnvironment(project, environment) {
			return errRefused{http.StatusBadRequest, "a project called " + project + " cannot have an environment called " + environment +
				": it would run in the namespace " + project + "-" + environment + ", which is not Vesta's to use for apps"}
		}
	}
	return nil
}

// checkApp refuses an action on a whole app, which reaches everywhere the app runs.
func (h *Handler) checkApp(c *gin.Context, appID string, action rbac.Action) error {
	app, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, appID)
	if errors.IsNotFound(err) {
		return errRefused{http.StatusNotFound, "app not found"}
	}
	if err != nil {
		return err
	}
	spec, _, _ := unstructuredNestedMap(app.Object, "spec")
	return h.checkEnvironments(c, getNestedString(spec, "project"), specEnvironmentNames(spec), action)
}

// checkSecretBinding refuses to add or remove a secret of an app in environments the caller
// may not act in. A binding that lists none applies everywhere the app runs.
func (h *Handler) checkSecretBinding(c *gin.Context, appSpec map[string]interface{}, listed []interface{}, action rbac.Action) error {
	var environments []string
	for _, e := range listed {
		if name, ok := e.(string); ok {
			environments = append(environments, name)
		}
	}
	if len(environments) == 0 {
		environments = specEnvironmentNames(appSpec)
	}
	return h.checkEnvironments(c, getNestedString(appSpec, "project"), environments, action)
}

// checkSharedSecret refuses to change a shared secret that has a copy in an environment the
// caller may not change secrets in. All copies change together, so one is enough.
func (h *Handler) checkSharedSecret(c *gin.Context, project, name string, secrets []unstructured.Unstructured) error {
	var environments []string
	for _, s := range secrets {
		if s.GetName() == name {
			// The namespace is what decides who reads it; a label only says so.
			environments = append(environments, strings.TrimPrefix(s.GetNamespace(), project+"-"))
		}
	}
	if len(environments) == 0 {
		return nil // nothing to change, which the caller finds out next
	}
	return h.checkEnvironments(c, project, environments, rbac.ActionSecrets)
}
