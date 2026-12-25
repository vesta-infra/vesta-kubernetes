package handlers

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/middleware"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/rbac"
	"kubernetes.getvesta.sh/api/internal/registry"
)

const (
	registryTemplateID = "registry"
	registryUsername   = "vesta"

	// The image reads its logins from a file and has no variable for their content, so the
	// file is written from the app's secret at startup.
	registryCommand = `printf '%s\n' "$HTPASSWD" > /tmp/htpasswd && ` +
		`export REGISTRY_AUTH=htpasswd REGISTRY_AUTH_HTPASSWD_REALM=Registry REGISTRY_AUTH_HTPASSWD_PATH=/tmp/htpasswd && ` +
		`exec registry serve /etc/docker/registry/config.yml`
)

// registryInstall is a container registry about to be deployed from its template, with the
// login that apps, builds and CI will use for it.
type registryInstall struct {
	Host       string
	Password   string
	Credential string // name of the Vesta registry credential
	secrets    map[string]string
}

// prepareRegistry checks everything that can be checked before anything is created. It
// answers the request itself when it returns nil.
func (h *Handler) prepareRegistry(c *gin.Context, project, appName string, environments []string, domain string) *registryInstall {
	refuse := func(code int, format string, args ...interface{}) *registryInstall {
		c.JSON(code, models.ErrorResponse{Code: code, Message: fmt.Sprintf(format, args...)})
		return nil
	}

	if len(environments) != 1 {
		return refuse(http.StatusBadRequest, "a registry runs in one environment; choose exactly one")
	}
	// Nodes pull images, and they cannot resolve in-cluster names, so there is no useful
	// registry without a real hostname.
	host := strings.ToLower(strings.TrimSpace(domain))
	if len(validation.IsDNS1123Subdomain(host)) > 0 || !strings.Contains(host, ".") {
		return refuse(http.StatusBadRequest, "a registry needs a hostname your nodes can reach, such as registry.example.com, without https:// or a path")
	}
	credential := appName + "-credentials"
	if len(validation.IsDNS1123Label(credential)) > 0 {
		return refuse(http.StatusBadRequest, "%q cannot be used as a name; use lowercase letters, digits and dashes", appName)
	}

	// The same permission as adding a registry credential by hand.
	if !rbac.Can(middleware.EffectiveRoleFor(c, h.DB, project, ""), rbac.ActionSecrets) {
		return refuse(http.StatusForbidden, "you do not have permission to add secrets to that project")
	}

	// Replacing either would break whatever already uses it.
	ctx := c.Request.Context()
	if _, err := h.K8s.GetResource(ctx, k8s.VestaAppGVR, vestaSystemNS, appName); err == nil {
		return refuse(http.StatusConflict, "an app named %q already exists", appName)
	} else if !apierrors.IsNotFound(err) {
		return refuse(http.StatusInternalServerError, "check for an existing app: %v", err)
	}
	if _, err := h.K8s.GetResource(ctx, k8s.VestaSecretGVR, vestaSystemNS, credential); err == nil {
		return refuse(http.StatusConflict, "a registry credential named %q already exists; delete it or choose another app name", credential)
	} else if !apierrors.IsNotFound(err) {
		return refuse(http.StatusInternalServerError, "check for an existing credential: %v", err)
	}

	password := generatePassword()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return refuse(http.StatusInternalServerError, "create the registry login: %v", err)
	}
	return &registryInstall{
		Host: host, Password: password, Credential: credential,
		secrets: map[string]string{
			"HTPASSWD": registryUsername + ":" + string(hash),
			// Without a fixed one, a restart fails every upload in progress.
			"REGISTRY_HTTP_SECRET": generatePassword(),
		},
	}
}

// ingress exposes the registry over HTTPS, which nodes require of a registry.
func (r *registryInstall) ingress(clusterIssuer string) map[string]interface{} {
	ing := map[string]interface{}{
		"domains": []interface{}{r.Host},
		"tls":     true,
		"annotations": map[string]interface{}{
			// nginx refuses bodies over 1 MB by default, which fails most image pushes.
			"nginx.ingress.kubernetes.io/proxy-body-size": "0",
		},
	}
	if clusterIssuer != "" {
		ing["clusterIssuer"] = clusterIssuer
	}
	return ing
}

// createRegistryCredential stores the login as a project registry credential, so it can be
// picked for builds and pulls like one for an external registry.
func (h *Handler) createRegistryCredential(ctx context.Context, project string, r *registryInstall) error {
	passwordRef, err := h.writeRegistryPassword(ctx, r.Credential, r.Password)
	if err != nil {
		return err
	}
	_, err = h.K8s.CreateResource(ctx, k8s.VestaSecretGVR, vestaSystemNS, map[string]interface{}{
		"apiVersion": "kubernetes.getvesta.sh/v1alpha1",
		"kind":       "VestaSecret",
		"metadata": map[string]interface{}{
			"name":      r.Credential,
			"namespace": vestaSystemNS,
			"labels":    map[string]interface{}{"kubernetes.getvesta.sh/type": "registry"},
		},
		"spec": map[string]interface{}{
			"type":    "kubernetes.io/dockerconfigjson",
			"scope":   SecretScopeProject,
			"project": project,
			"dockerConfig": map[string]interface{}{
				"registry":          r.Host,
				"username":          registryUsername,
				"passwordSecretRef": passwordRef,
				"flavor":            registry.FlavorGenericV2,
			},
		},
	})
	if err != nil {
		h.deleteRegistryPassword(ctx, r.Credential)
	}
	return err
}

// replaceSecretData overwrites a VestaSecret left behind by a deleted app of the same name.
// Keeping its old login would leave a registry that refuses the credential just created.
func (h *Handler) replaceSecretData(ctx context.Context, namespace, name string, spec map[string]interface{}) error {
	existing, err := h.K8s.GetResource(ctx, k8s.VestaSecretGVR, namespace, name)
	if err != nil {
		return err
	}
	existing.Object["spec"] = spec
	_, err = h.K8s.UpdateResource(ctx, k8s.VestaSecretGVR, namespace, existing)
	return err
}
