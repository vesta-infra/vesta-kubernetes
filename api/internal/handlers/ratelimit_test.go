package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kubernetes.getvesta.sh/api/internal/k8s"
)

const rps = "nginx.ingress.kubernetes.io/limit-rps"

func rateLimitCall(t *testing.T, h *Handler, method, body string) (int, string) {
	t.Helper()
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "developer"); c.Set("userId", "u") })
	r.GET("/apps/:appId/rate-limits", h.GetRateLimits)
	r.PUT("/apps/:appId/rate-limits", h.UpdateRateLimits)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, "/apps/web/rate-limits?environment=dev", strings.NewReader(body)))
	return w.Code, w.Body.String()
}

func rateLimitHandler(t *testing.T, class string, annotations obj) *Handler {
	h := newEnvHandler(t)
	app := clusterObj("kubernetes.getvesta.sh/v1alpha1", "VestaApp", "vesta-system", "web", obj{"spec": obj{"project": "shop",
		"environments": []interface{}{obj{"name": "dev", "ingress": obj{"annotations": annotations}}}}})
	ing := clusterObj("networking.k8s.io/v1", "Ingress", "shop-dev", "web", obj{"spec": obj{"ingressClassName": class}})
	h.K8s.Dynamic = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.VestaAppGVR: "VestaAppList", k8s.IngressGVR: "IngressList", k8s.VestaConfigGVR: "VestaConfigList", k8s.IngressClassGVR: "IngressClassList",
	}, app, ing)
	return h
}

func TestRateLimitsSayWhetherTheyAreEnforced(t *testing.T) {
	for class, want := range map[string]string{
		"nginx": `"controller":"nginx","enforced":true`, "traefik-internal": `"controller":"traefik","enforced":false`, "envoy": `"controller":"other","enforced":false`,
	} {
		h := rateLimitHandler(t, class, obj{rps: "5"})
		if _, body := rateLimitCall(t, h, "GET", ""); !strings.Contains(body, want) {
			t.Errorf("%s: %s", class, body)
		}
	}
	// Saving is what turns old limits on for Traefik, and keeps other annotations.
	h := rateLimitHandler(t, "traefik", obj{rps: "5", "example.com/keep": "yes"})
	if code, body := rateLimitCall(t, h, "PUT", `{"environment":"dev","limits":{"`+rps+`":"7"},"proxies":2}`); code != 200 {
		t.Fatal(body)
	}
	if _, body := rateLimitCall(t, h, "GET", ""); !strings.Contains(body, `"enforced":true`) || !strings.Contains(body, `"proxies":2`) || !strings.Contains(body, `"7"`) {
		t.Error(body)
	}
	// A caller that does not know about proxies leaves the setting alone.
	rateLimitCall(t, h, "PUT", `{"environment":"dev","limits":{"`+rps+`":"8"}}`)
	if _, body := rateLimitCall(t, h, "GET", ""); !strings.Contains(body, `"proxies":2`) {
		t.Error(body)
	}
	rateLimitCall(t, h, "PUT", `{"environment":"dev","limits":{"`+rps+`":"0"}}`)
	envs := at(t, getObj(t, h, k8s.VestaAppGVR, "web"), "spec", "environments").([]interface{})
	if got := at(t, envs[0].(map[string]interface{}), "ingress", "annotations").(map[string]interface{}); len(got) != 1 || got["example.com/keep"] != "yes" {
		t.Errorf("after clearing: %v", got)
	}
}

func TestBadRateLimitsAreRefused(t *testing.T) {
	for _, body := range []string{
		`{"environment":"dev","limits":{"` + rps + `":"abc"}}`, `{"environment":"dev","limits":{"` + rps + `":"-5"}}`,
		`{"environment":"dev","limits":{"` + rps + `":"1.5"}}`, `{"environment":"dev","limits":{"other":"1"}}`,
		`{"environment":"dev","limits":{"` + rps + `":"5"},"proxies":-1}`,
	} {
		if code, got := rateLimitCall(t, rateLimitHandler(t, "nginx", obj{}), "PUT", body); code != 400 {
			t.Errorf("%s: %d %s", body, code, got)
		}
	}
}

func TestRateLimitMiddlewareMustLimitSomething(t *testing.T) {
	src := func(kv ...interface{}) obj { return obj{kv[0].(string): kv[1]} }
	for name, tc := range map[string]struct {
		config obj
		ok     bool
	}{
		"plain":            {obj{"average": 5.0, "burst": 10.0, "period": "1m"}, true},
		"from YAML":        {obj{"average": int64(5), "sourceCriterion": src("ipDepth", int64(1))}, true},
		"no average":       {obj{"burst": 5.0}, false},
		"zero average":     {obj{"average": 0.0}, false},
		"negative":         {obj{"average": -5.0}, false},
		"decimal":          {obj{"average": 1.5}, false},
		"text":             {obj{"average": "10"}, false},
		"misspelt":         {obj{"average": 5.0, "brust": 5.0}, false},
		"bad period":       {obj{"average": 5.0, "period": "minute"}, false},
		"Traefik's nested": {obj{"average": 5.0, "sourceCriterion": src("ipStrategy", obj{"depth": 1.0})}, false},
		"two criteria":     {obj{"average": 5.0, "sourceCriterion": obj{"ipDepth": 1.0, "requestHost": true}}, false},
	} {
		if err := validateMiddlewarePayload(middlewareRequest{Type: "rateLimit", Config: tc.config}); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
