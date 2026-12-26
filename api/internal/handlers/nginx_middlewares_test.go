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

func TestMiddlewareNoticesDependOnTheController(t *testing.T) {
	mw := func(name string, spec obj) runtime.Object {
		return clusterObj("kubernetes.getvesta.sh/v1alpha1", "VestaMiddleware", "vesta-system", name, obj{"spec": spec})
	}
	origins := []interface{}{"https://a.test"}
	get := func(class string) string {
		h := newEnvHandler(t)
		app := clusterObj("kubernetes.getvesta.sh/v1alpha1", "VestaApp", "vesta-system", "web", obj{"spec": obj{"project": "shop",
			"environments": []interface{}{obj{"name": "dev", "ingress": obj{"middlewares": []interface{}{
				"gate", "gate2", "office", "limit", "by-host", "cors", "cors-plus", "secure", "zip"}}}}}})
		h.K8s.Dynamic = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			k8s.VestaAppGVR: "VestaAppList", k8s.IngressGVR: "IngressList", k8s.VestaMiddlewareGVR: "VestaMiddlewareList",
		}, app, clusterObj("networking.k8s.io/v1", "Ingress", "shop-dev", "web", obj{"spec": obj{"ingressClassName": class}}),
			mw("gate", obj{"type": "basicAuth", "basicAuth": obj{"secretName": "x"}}), mw("gate2", obj{"type": "basicAuth", "basicAuth": obj{"secretName": "y"}}),
			mw("office", obj{"type": "ipAllowList", "ipAllowList": obj{}}), mw("limit", obj{"type": "rateLimit", "rateLimit": obj{"average": int64(5)}}),
			mw("by-host", obj{"type": "rateLimit", "rateLimit": obj{"average": int64(5), "sourceCriterion": obj{"requestHost": true}}}),
			mw("cors", obj{"type": "headers", "headers": obj{"accessControlAllowOriginList": origins}}),
			mw("cors-plus", obj{"type": "headers", "headers": obj{"accessControlAllowOriginList": origins, "frameDeny": true}}),
			mw("secure", obj{"type": "headers", "headers": obj{"frameDeny": true}}), mw("zip", obj{"type": "compress", "compress": obj{}}))
		r := gin.New()
		r.GET("/apps/:appId/middlewares", h.GetAppMiddlewares)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/apps/web/middlewares?environment=dev", nil))
		return w.Body.String()
	}

	body := get("nginx")
	for _, want := range []string{`"gate":{"active":true`, `"gate2":{"active":false`, `"by-host":{"active":false`, `"cors-plus":{"active":true`,
		`"secure":{"active":false`, `"zip":{"active":false,"message":"compress middlewares need Traefik`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s in %s", want, body)
		}
	}
	for _, quiet := range []string{`"office":{`, `"limit":{`, `"cors":{`} {
		if strings.Contains(body, quiet) {
			t.Errorf("needless notice %s in %s", quiet, body)
		}
	}
	if body := get("traefik"); !strings.Contains(body, `"notices":{}`) {
		t.Errorf("on Traefik: %s", body)
	}
	if body := get("envoy"); strings.Count(body, `"active":false`) != 9 {
		t.Errorf("on another controller: %s", body)
	}
}
