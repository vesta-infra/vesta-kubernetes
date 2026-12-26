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

func TestHostnamesOf(t *testing.T) {
	envs := func(e ...interface{}) []interface{} { return e }
	const pattern = "{{app}}-{{env}}.{{domain}}"
	for name, tc := range map[string]struct {
		app      obj
		envs     []interface{}
		template string
		want     string
	}{
		"own domains win":                {obj{"domain": "app.com"}, envs(obj{"name": "prod", "ingress": obj{"domain": "old.com", "domains": []interface{}{"Shop.com", "www.shop.com"}}}), pattern, "shop.com www.shop.com"},
		"single domain":                  {nil, envs(obj{"name": "prod", "ingress": obj{"domain": "shop.com"}}), pattern, "shop.com"},
		"pattern beats the app's domain": {obj{"domain": "app.com"}, envs(obj{"name": "dev"}, obj{"name": "prod"}), pattern, "web-dev.x.com web-prod.x.com"},
		"app's domain":                   {obj{"domain": "app.com"}, envs(obj{"name": "dev"}, obj{"name": "prod"}), "", "app.com"},
		"redirects":                      {obj{"redirectDomains": []interface{}{"a.com"}}, envs(obj{"name": "dev", "ingress": obj{"domain": "d.com"}}, obj{"name": "prod", "ingress": obj{"domain": "p.com", "redirectDomains": []interface{}{"b.com"}}}), "", "d.com a.com p.com b.com"},
		"not exposed":                    {nil, envs(obj{"name": "prod"}), pattern, ""},
	} {
		spec := obj{}
		if tc.app != nil {
			spec["ingress"] = tc.app
		}
		if got := strings.Join(hostnamesOf("web", spec, tc.envs, tc.template, "x.com"), " "); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

func TestListAppsGivesTheirDomains(t *testing.T) {
	list := func(objects ...runtime.Object) *httptest.ResponseRecorder {
		h := newEnvHandler(t)
		h.K8s.Dynamic = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			k8s.VestaAppGVR: "VestaAppList", k8s.VestaConfigGVR: "VestaConfigList", k8s.VestaEnvironmentGVR: "VestaEnvironmentList"}, objects...)
		r := gin.New()
		r.GET("/apps", h.ListApps)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/apps", nil))
		return w
	}
	// This one runs in every environment of its project, and only the operator knew that.
	web := resource("VestaApp", "web", obj{}, obj{"project": "shop", "ingress": obj{"tls": true}})
	env := func(name, project string) runtime.Object {
		return resource("VestaEnvironment", name, obj{"kubernetes.getvesta.sh/project": project}, obj{})
	}
	config := vestaConfigWith(obj{"domain": "x.com", "domainTemplate": "{{app}}-{{env}}.{{domain}}"})
	expect(t, list(web, config, env("dev", "shop"), env("live", "other")), 200, `"domains":["web-dev.x.com"]`)
	expect(t, list(web), 200, `"domains":[]`)
}
