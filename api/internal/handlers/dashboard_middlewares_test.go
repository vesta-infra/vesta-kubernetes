package handlers

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kubernetes.getvesta.sh/api/internal/k8s"
)

// dashboardRig serves the dashboard at vesta.example.com to somebody at 198.51.100.9.
func dashboardRig(t *testing.T, class string, objects ...runtime.Object) (*Handler, func(role, method, path, body string) *httptest.ResponseRecorder) {
	t.Helper()
	h := newEnvHandler(t)
	if class != "" {
		objects = append(objects, &unstructured.Unstructured{Object: obj{"apiVersion": "networking.k8s.io/v1", "kind": "Ingress",
			"metadata": obj{"name": "vesta-ui", "namespace": "vesta-system",
				"labels": obj{"app.kubernetes.io/part-of": "vesta", "app.kubernetes.io/component": "ui"}},
			"spec": obj{"ingressClassName": class, "rules": []interface{}{obj{"host": "vesta.example.com"}}}}})
	}
	h.K8s.Dynamic = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.VestaMiddlewareGVR: "VestaMiddlewareList", k8s.IngressGVR: "IngressList", k8s.IngressClassGVR: "IngressClassList", k8s.VestaAppGVR: "VestaAppList",
	}, objects...)
	return h, func(role, method, path, body string) *httptest.ResponseRecorder {
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Set("role", role) })
		r.GET("/dashboard", h.GetDashboardMiddlewares)
		r.PUT("/dashboard", h.UpdateDashboardMiddlewares)
		r.PUT("/middlewares/:name", h.UpdateMiddleware)
		r.DELETE("/middlewares/:name", h.DeleteMiddleware)
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Host = "vesta.example.com"
		req.Header.Set("X-Forwarded-For", "198.51.100.9, 10.42.0.3")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
}

func mwRes(name, kind string, body obj) *unstructured.Unstructured {
	return resource("VestaMiddleware", name, obj{}, obj{"type": kind, kind: body})
}

func ranges(values ...interface{}) obj { return obj{"sourceRange": values} }

func TestDashboardMiddlewaresAreChosen(t *testing.T) {
	broken := mwRes("broken", "headers", obj{"stsSeconds": int64(1)})
	broken.Object["status"] = obj{"ready": false, "reason": "it is bad"}
	h, do := dashboardRig(t, "traefik",
		mwRes("home", "ipAllowList", ranges("198.51.100.0/24")), mwRes("office", "ipAllowList", ranges("10.0.0.0/8")),
		mwRes("limit", "rateLimit", obj{"average": int64(50)}), mwRes("password", "basicAuth", obj{"secretName": "s"}),
		mwRes("digest", "raw", obj{"digestAuth": obj{"secret": "s"}}), broken)

	expect(t, do("admin", "GET", "/dashboard", ""), 200, `"middlewares":[],"pending":false`)
	expect(t, do("admin", "GET", "/dashboard", ""), 200, "No burst is set")
	for body, want := range map[string]string{
		`{}`: "middlewares is required", `{"middlewares":["home","home"]}`: "listed twice", `{"middlewares":["nope"]}`: "no such middleware",
		`{"middlewares":["home,office"]}`: "no such middleware", `{"middlewares":["password"]}`: "same header",
		`{"middlewares":["digest"]}`: "same header", `{"middlewares":["broken"]}`: "it is bad",
	} {
		expect(t, do("admin", "PUT", "/dashboard", body), 400, want)
	}

	// The proxy's own 10.42.0.3 is on the office list, but it is not where the caller is.
	expect(t, do("admin", "PUT", "/dashboard", `{"middlewares":["office"]}`), 409, "connecting from 198.51.100.9")
	expect(t, do("admin", "PUT", "/dashboard", `{"middlewares":["limit","home"]}`), 200, `["limit","home"]`)
	expect(t, do("admin", "GET", "/dashboard", ""), 200, `"pending":true`)
	expect(t, do("admin", "PUT", "/dashboard", `{"middlewares":["office"],"allowLockout":true}`), 200, "office")
	// Already in front of the dashboard, so there is nothing new to confirm.
	expect(t, do("admin", "PUT", "/dashboard", `{"middlewares":["office","limit"]}`), 200, "office")

	ing, _ := h.findUIIngress(context.Background())
	if got := ing.GetAnnotations()[dashboardMiddlewaresAnnotation]; got != "office,limit" {
		t.Errorf("stored %q", got)
	}
	for recorded, pending := range map[string]bool{`{"for":"office,limit"}`: false, `{"for":"office"}`: true, "": true} {
		ing.SetAnnotations(map[string]string{dashboardMiddlewaresAnnotation: "office,limit", dashboardAppliedAnnotation: recorded})
		if dashboardMiddlewaresPending(ing) != pending {
			t.Errorf("record %q: pending should be %v", recorded, pending)
		}
	}
	expect(t, do("admin", "PUT", "/dashboard", `{"middlewares":[]}`), 200, `"middlewares":[]`)
}

func TestDashboardMiddlewaresNeedAUsableIngress(t *testing.T) {
	_, do := dashboardRig(t, "")
	expect(t, do("admin", "GET", "/dashboard", ""), 200, `"configured":false`)
	expect(t, do("admin", "PUT", "/dashboard", `{"middlewares":[]}`), 409, "no hostname yet")
	_, do = dashboardRig(t, "haproxy", mwRes("limit", "rateLimit", obj{"average": int64(5)}))
	expect(t, do("admin", "PUT", "/dashboard", `{"middlewares":["limit"]}`), 400, "need Traefik or NGINX")
	_, do = dashboardRig(t, "nginx", mwRes("small", "compress", obj{}), mwRes("limit", "rateLimit", obj{"average": int64(5)}))
	expect(t, do("admin", "PUT", "/dashboard", `{"middlewares":["small"]}`), 400, "need Traefik")
	expect(t, do("admin", "PUT", "/dashboard", `{"middlewares":["limit"]}`), 200, "limit")
}

func TestOnlyAdminsChangeWhatGuardsTheDashboard(t *testing.T) {
	_, do := dashboardRig(t, "traefik", mwRes("home", "ipAllowList", ranges("198.51.100.9")), mwRes("other", "ipAllowList", ranges("10.0.0.0/8")))
	expect(t, do("admin", "PUT", "/dashboard", `{"middlewares":["home"]}`), 200, "home")
	const open = `{"type":"ipAllowList","config":{"sourceRange":["0.0.0.0/0"]}}`
	expect(t, do("developer", "PUT", "/middlewares/home", open), 403, "only an admin")
	expect(t, do("developer", "DELETE", "/middlewares/home?force=true", ""), 403, "only an admin")
	expect(t, do("developer", "PUT", "/middlewares/other", open), 200, "other")
	expect(t, do("admin", "PUT", "/middlewares/home", open), 200, "home")
	expect(t, do("admin", "PUT", "/middlewares/home", `{"type":"basicAuth","config":{"secretName":"s"}}`), 409, "same header")
	expect(t, do("admin", "DELETE", "/middlewares/home?force=true", ""), 409, "remove it under Settings")
}

func TestLockoutWarning(t *testing.T) {
	list := func(body obj) obj { return obj{"type": "ipAllowList", "ipAllowList": body} }
	for name, tc := range map[string]struct {
		spec obj
		peer string
		want string
	}{
		"in a range":       {list(ranges("10.0.0.0/8", "198.51.100.0/24")), "198.51.100.9", ""},
		"IPv6":             {list(ranges("2001:db8::/32")), "2001:db8::1", ""},
		"not on it":        {list(ranges("10.0.0.0/8")), "198.51.100.9", "not on this list"},
		"port-forward":     {list(ranges("0.0.0.0/0")), "", "cannot tell"},
		"counts proxies":   {list(obj{"sourceRange": []interface{}{"0.0.0.0/0"}, "ipStrategy": obj{"depth": int64(1)}}), "198.51.100.9", "cannot tell"},
		"raw, old name":    {obj{"type": "raw", "raw": obj{"ipWhiteList": ranges("10.0.0.0/8")}}, "198.51.100.9", "not on this list"},
		"not an allowlist": {obj{"type": "compress", "compress": obj{}}, "", ""},
	} {
		if got := lockoutRisk(tc.spec, tc.peer); (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
	for forwarded, want := range map[string]string{"198.51.100.9, 10.42.0.3": "198.51.100.9", "6.6.6.6, 198.51.100.9, 10.42.0.3": "198.51.100.9", "127.0.0.1": "", "": ""} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = "vesta.example.com:443"
		r.Header.Set("X-Forwarded-For", forwarded)
		if got := ingressPeer(r, "vesta.example.com"); got != want {
			t.Errorf("%q: peer %q, want %q", forwarded, got, want)
		}
		if ingressPeer(r, "elsewhere.example.com") != "" {
			t.Error("trusted a request that came another way")
		}
	}
}
