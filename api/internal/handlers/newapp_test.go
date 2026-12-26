package handlers

import (
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/runtime"

	"kubernetes.getvesta.sh/api/internal/k8s"
)

func appCall(t *testing.T, h *Handler, path, body string) {
	t.Helper()
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "developer"); c.Set("userId", "u") })
	r.POST("/projects/:projectId/apps", h.CreateApp)
	r.POST("/projects/:projectId/environments/:env/clone", h.CloneEnvironment)
	r.POST("/apps/:appId/clone", h.CloneApp)
	r.POST("/apps/:appId/start", h.StartApp)
	r.POST("/apps/:appId/stop", h.StopApp)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(body)))
	if w.Code >= 300 {
		t.Fatalf("%s: %d %s", path, w.Code, w.Body)
	}
}

func appState(t *testing.T, h *Handler, name string) (desired, waiting interface{}) {
	t.Helper()
	app := getObj(t, h, k8s.VestaAppGVR, name)
	return at(t, app, "spec", "desiredState"), at(t, app, "metadata", "annotations", awaitingFirstStartAnnotation)
}

func TestNewAppWaitsToBeStarted(t *testing.T) {
	h := newEnvHandler(t, testProject("shop", deploying("dev", "main")))
	appCall(t, h, "/projects/shop/apps", `{"name":"web","environments":[{"name":"dev"}],"runtime":{"port":80}}`)
	if desired, waiting := appState(t, h, "web"); desired != "stopped" || waiting != "true" {
		t.Errorf("created %v, waiting %v", desired, waiting)
	}

	appCall(t, h, "/apps/web/start", "")
	if desired, waiting := appState(t, h, "web"); desired != "running" || waiting != nil {
		t.Errorf("after starting: %v, waiting %v", desired, waiting)
	}

	// Stopping it later is an ordinary stop.
	appCall(t, h, "/apps/web/stop", "")
	if desired, waiting := appState(t, h, "web"); desired != "stopped" || waiting != nil {
		t.Errorf("after stopping: %v, waiting %v", desired, waiting)
	}
}

func TestNewAppCanAskToStartStraightAway(t *testing.T) {
	h := newEnvHandler(t, testProject("shop", deploying("dev", "main")))
	appCall(t, h, "/projects/shop/apps", `{"name":"web","start":true,"runtime":{"port":80}}`)
	if desired, waiting := appState(t, h, "web"); desired != nil || waiting != nil {
		t.Errorf("created %v, waiting %v", desired, waiting)
	}
}

// ingressApp has a hostname in dev, and one at app level when appDomain is set.
func ingressApp(appDomain string) runtime.Object {
	spec := obj{
		"project": "shop", "image": obj{"repository": "ghcr.io/acme/web", "tag": "v1"},
		"environments": []interface{}{
			obj{"name": "dev", "replicas": int64(2), "ingress": obj{"domains": []interface{}{"dev.example.com"}, "tls": true}},
			obj{"name": "prod"},
		},
	}
	if appDomain != "" {
		spec["ingress"] = obj{"domain": appDomain}
	}
	return resource("VestaApp", "web", obj{"kubernetes.getvesta.sh/project": "shop"}, spec)
}

func TestClonedAppHasNoIngressAndIsStopped(t *testing.T) {
	h := newEnvHandler(t, ingressApp("example.com"))
	before := getObj(t, h, k8s.VestaAppGVR, "web")
	appCall(t, h, "/apps/web/clone", `{"name":"web2"}`)

	spec := getObj(t, h, k8s.VestaAppGVR, "web2")["spec"]
	want := map[string]interface{}{
		"project": "shop", "desiredState": "stopped",
		"image":        map[string]interface{}{"repository": "ghcr.io/acme/web", "tag": "v1"},
		"environments": []interface{}{map[string]interface{}{"name": "dev", "replicas": int64(2)}, map[string]interface{}{"name": "prod"}},
	}
	if !reflect.DeepEqual(spec, want) {
		t.Errorf("clone is %v, want %v", spec, want)
	}
	if after := getObj(t, h, k8s.VestaAppGVR, "web"); !reflect.DeepEqual(before, after) {
		t.Errorf("the original changed to %v", after)
	}
}

func TestClonedEnvironmentHasNoIngress(t *testing.T) {
	for name, tc := range map[string]struct {
		appDomain string
		want      interface{}
	}{
		"nothing to fall back to":    {"", nil},
		"app has a hostname as well": {"example.com", map[string]interface{}{"domains": []interface{}{""}}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newEnvHandler(t, testProject("shop", deploying("dev", "main")), ingressApp(tc.appDomain))
			appCall(t, h, "/projects/shop/environments/dev/clone", `{"name":"qa"}`)
			envs := at(t, getObj(t, h, k8s.VestaAppGVR, "web"), "spec", "environments")
			if got := at(t, envs, 2, "ingress"); at(t, envs, 2, "name") != "qa" || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("clone's ingress is %v, want %v", got, tc.want)
			}
			if at(t, envs, 0, "ingress", "domains", 0) != "dev.example.com" {
				t.Error("the source environment lost its hostname")
			}
		})
	}
}
