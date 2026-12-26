package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/middleware"
	"kubernetes.getvesta.sh/api/internal/rbac"
)

// "vesta" + "system" is the namespace Vesta runs in.
func TestAnEnvironmentCannotShareAReservedNamespace(t *testing.T) {
	h := newEnvHandler(t, testProject("vesta", obj{"name": "dev"}), testProject("kube", obj{"name": "dev"}), testProject("shop", obj{"name": "dev"}))
	send := func(role, method, path, body string) *httptest.ResponseRecorder {
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Set("role", role); c.Set("userId", "u") })
		r.POST("/projects/:projectId/environments", h.CreateEnvironment)
		r.POST("/projects/:projectId/environments/:env/clone", h.CloneEnvironment)
		r.PUT("/projects/:projectId", h.UpdateProject)
		// A route that takes the environment from its path, with nothing to look it up in.
		r.POST("/projects/:projectId/environments/:env/secrets", middleware.RequireAccess(h.DB, nil, rbac.ActionSecrets), func(c *gin.Context) { c.Status(200) })
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
	for _, role := range []string{"developer", "admin"} {
		expect(t, send(role, "POST", "/projects/vesta/environments", `{"name":"system"}`), 400, "vesta-system")
		expect(t, send(role, "POST", "/projects/kube/environments", `{"name":"system"}`), 400, "kube-system")
		expect(t, send(role, "POST", "/projects/vesta/environments/dev/clone", `{"name":"system"}`), 400, "vesta-system")
		expect(t, send(role, "PUT", "/projects/vesta", `{"environments":[{"name":"dev"},{"name":"system"}]}`), 400, "vesta-system")
	}
	spec, _, _ := unstructuredNestedMap(getObj(t, h, k8s.VestaProjectGVR, "vesta"), "spec")
	if names := specEnvironmentNames(spec); len(names) != 1 {
		t.Errorf("vesta has %v", names)
	}
	expect(t, send("developer", "POST", "/projects/vesta/environments/system/secrets", ""), 403, "vesta/system")
	expect(t, send("developer", "POST", "/projects/vesta/environments/dev/secrets", ""), 200, "")
	expect(t, send("developer", "POST", "/projects/shop/environments", `{"name":"system"}`), 201, "")
	expect(t, send("developer", "POST", "/projects/vesta/environments", `{"name":"prod"}`), 201, "")
}
