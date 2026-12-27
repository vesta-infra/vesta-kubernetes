package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/git"
	"kubernetes.getvesta.sh/api/internal/k8s"
)

// None of these routes says in its URL which environments it reaches, so the gate in front
// of them only checks the project. The user here maintains the project and views production.
func TestActionsAreRefusedInEveryEnvironmentTheyReach(t *testing.T) {
	dsn := os.Getenv("VESTA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("VESTA_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	database, err := db.New(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.SetSetting(ctx, db.SettingRBACEnforcement, "true", ""); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.DeleteSetting(ctx, db.SettingRBACEnforcement) }()

	stamp := time.Now().UnixNano()
	shop := fmt.Sprintf("shop-%d", stamp)
	user := func(name, prodRole string) string {
		id := fmt.Sprintf("%s-%d", name, stamp)
		u, err := database.CreateUser(ctx, id+"@example.com", id, "Passw0rd-test", name, "developer")
		if err != nil {
			t.Fatal(err)
		}
		if err := database.AddProjectMember(ctx, shop, u.ID, "maintainer"); err != nil {
			t.Fatal(err)
		}
		if prodRole != "" {
			if err := database.SetProjectEnvRole(ctx, shop, "prod", u.ID, prodRole); err != nil {
				t.Fatal(err)
			}
		}
		return u.ID
	}
	everywhere, viewsProd, deploysProd := user("everywhere", ""), user("viewsprod", "viewer"), user("deploysprod", "deployer")

	envs := func(names ...string) []interface{} {
		out := []interface{}{}
		for _, n := range names {
			out = append(out, obj{"name": n})
		}
		return out
	}
	bound := func(name string, environments ...interface{}) obj {
		b := obj{"secretRef": obj{"name": name}}
		if len(environments) > 0 {
			b["environments"] = environments
		}
		return b
	}
	labels := obj{"kubernetes.getvesta.sh/project": shop, "kubernetes.getvesta.sh/shared": "true"}
	cluster := func() *Handler {
		app := func(name string, spec obj) *unstructured.Unstructured {
			spec["project"] = shop
			spec["runtime"] = obj{"secrets": []interface{}{bound("all"), bound("both", "dev", "prod"), bound("indev", "dev"),
				bound(addonSecretName("dball")), bound(addonSecretName("dbdev"), "dev")}}
			return resource("VestaApp", name, labels, spec)
		}
		secret := func(env, name string) *unstructured.Unstructured {
			s := resource("VestaSecret", name, labels, obj{"data": obj{"A": "value-in-" + env}})
			s.SetNamespace(shop + "-" + env)
			return s
		}
		h := newEnvHandler(t, resource("VestaProject", shop, obj{}, obj{"environments": envs("dev", "prod")}),
			app("web", obj{"environments": envs("dev", "prod")}), app("lab", obj{"environments": envs("dev")}), app("anywhere", obj{}),
			secret("dev", "keys"), secret("prod", "keys"), secret("dev", "devkeys"), secret("prod", "prodkeys"),
			resource("VestaAddon", "dball", labels, obj{}), resource("VestaAddon", "dbprod", labels, obj{"environment": "prod"}),
			resource("VestaAddon", "dbdev", labels, obj{"environment": "dev"}),
			resource("VestaAddon", "bankdb", obj{"kubernetes.getvesta.sh/project": "bank"}, obj{"environment": "dev"}))
		h.DB = database
		h.K8s.Clientset = k8sfake.NewSimpleClientset()
		h.GitProviders = git.NewRegistry(&fakeRepo{sha: "c"})
		return h
	}
	contents := func(h *Handler) string {
		var out strings.Builder
		project, _ := h.K8s.GetResource(ctx, k8s.VestaProjectGVR, vestaSystemNS, shop)
		_ = json.NewEncoder(&out).Encode(project)
		for _, name := range []string{"web", "lab", "anywhere", "new"} {
			o, _ := h.K8s.GetResource(ctx, k8s.VestaAppGVR, vestaSystemNS, name)
			_ = json.NewEncoder(&out).Encode(o)
		}
		for _, name := range []string{"dball", "dbprod", "dbdev", "bankdb", "new"} {
			o, _ := h.K8s.GetResource(ctx, k8s.VestaAddonGVR, vestaSystemNS, name)
			_ = json.NewEncoder(&out).Encode(o)
		}
		secrets, err := h.K8s.Dynamic.Resource(k8s.VestaSecretGVR).List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		_ = json.NewEncoder(&out).Encode(secrets.Items)
		sources, err := database.ListConfigSources(ctx, shop)
		if err != nil {
			t.Fatal(err)
		}
		_ = json.NewEncoder(&out).Encode(sources)
		return out.String()
	}
	send := func(h *Handler, userID, role, method, path, body string) *httptest.ResponseRecorder {
		r := gin.New()
		// The simulated cluster panics on some of what a template creates, once it is allowed.
		r.Use(gin.RecoveryWithWriter(io.Discard))
		r.Use(func(c *gin.Context) { c.Set("role", role); c.Set("userId", userID) })
		r.DELETE("/apps/:appId", h.DeleteApp)
		r.POST("/apps/:appId/sleep", h.SleepApp)
		r.POST("/apps/:appId/wake", h.WakeApp)
		r.POST("/apps/:appId/stop", h.StopApp)
		r.POST("/apps/:appId/start", h.StartApp)
		r.POST("/apps/:appId/clone", h.CloneApp)
		r.POST("/apps/:appId/shared-secrets", h.BindSharedSecret)
		r.DELETE("/apps/:appId/shared-secrets/:name", h.UnbindSharedSecret)
		r.POST("/apps/:appId/addons", h.BindAddon)
		r.DELETE("/apps/:appId/addons/:name", h.UnbindAddon)
		r.POST("/templates/:id/deploy", h.DeployTemplate)
		p := r.Group("/p")
		p.Use(func(c *gin.Context) { c.Params = append(c.Params, gin.Param{Key: "projectId", Value: shop}) })
		p.PUT("", h.UpdateProject)
		p.DELETE("", h.DeleteProject)
		p.POST("/environments/:env/clone", h.CloneEnvironment)
		p.GET("/shared-secrets/:name/reveal", h.RevealSharedSecret)
		r.PUT("/secrets/:secretId", h.UpdateSecret)
		r.DELETE("/secrets/:secretId", h.DeleteSecret)
		p.POST("/apps", h.CreateApp)
		p.POST("/shared-secrets", h.CreateSharedSecret)
		p.PUT("/shared-secrets/:name", h.UpdateSharedSecret)
		p.DELETE("/shared-secrets/:name", h.DeleteSharedSecret)
		p.POST("/shared-secrets/:name/sync", h.SyncSharedSecret)
		p.POST("/addons", h.CreateAddon)
		p.DELETE("/addons/:name", h.DeleteAddon)
		p.POST("/config-sources", h.CreateConfigSource)
		p.PUT("/config-sources/:sourceId", h.UpdateConfigSource)
		p.DELETE("/config-sources/:sourceId", h.DeleteConfigSource)
		p.POST("/config-sources/:sourceId/sync", h.SyncConfigSource)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}

	const deploy, write = true, false
	type route struct {
		call, body string
		deploys    bool // a deployer may do it
		inDev      bool // it stays out of production
	}
	routes := []route{
		{"DELETE /apps/web", "", write, false}, {"DELETE /apps/lab", "", write, true}, {"DELETE /apps/anywhere", "", write, false},
		{"POST /apps/web/clone", `{"name":"new"}`, write, false}, {"POST /apps/lab/clone", `{"name":"new"}`, write, true},
		{"POST /apps/anywhere/clone", `{"name":"new"}`, write, false},
		{"POST /p/apps", `{"runtime":{"port":80},"name":"new","environments":[{"name":"prod"}]}`, write, false},
		{"POST /p/apps", `{"runtime":{"port":80},"name":"new","environments":[{"name":"dev"}]}`, write, true}, {"POST /p/apps", `{"runtime":{"port":80},"name":"new"}`, write, false},
		{"POST /templates/redis/deploy", `{"project":"` + shop + `","name":"new","environments":["dev","prod"]}`, write, false},
		{"POST /templates/redis/deploy", `{"project":"` + shop + `","name":"new","environments":["dev"]}`, write, true},
		{"POST /templates/redis/deploy", `{"project":"` + shop + `","name":"new"}`, write, false},

		{"POST /apps/web/shared-secrets", `{"name":"keys","environment":"prod"}`, write, false},
		{"POST /apps/web/shared-secrets", `{"name":"keys","environment":"dev"}`, write, true},
		{"DELETE /apps/web/shared-secrets/all", "", write, false}, {"DELETE /apps/web/shared-secrets/all?environment=dev", "", write, false},
		{"DELETE /apps/web/shared-secrets/both", "", write, false}, {"DELETE /apps/web/shared-secrets/both?environment=prod", "", write, false},
		{"DELETE /apps/web/shared-secrets/both?environment=dev", "", write, true}, {"DELETE /apps/web/shared-secrets/indev", "", write, true},
		{"DELETE /apps/lab/shared-secrets/all", "", write, true},
		{"POST /p/shared-secrets", `{"name":"new","data":{"A":"2"}}`, write, false},
		{"POST /p/shared-secrets", `{"name":"keys","data":{"A":"2"},"environments":["prod"]}`, write, false},
		{"POST /p/shared-secrets", `{"name":"new","data":{"A":"2"},"environments":["dev"]}`, write, true},
		{"PUT /p/shared-secrets/keys", `{"data":{"A":"2"}}`, write, false}, {"PUT /p/shared-secrets/devkeys", `{"data":{"A":"2"}}`, write, true},
		{"DELETE /p/shared-secrets/keys", "", write, false}, {"DELETE /p/shared-secrets/devkeys", "", write, true},
		{"POST /p/shared-secrets/keys/sync", "", write, false}, {"POST /p/shared-secrets/devkeys/sync", "", write, true},

		{"POST /apps/web/addons", `{"addon":"new"}`, write, false}, {"POST /apps/web/addons", `{"addon":"new","environments":["prod"]}`, write, false},
		{"POST /apps/web/addons", `{"addon":"new","environments":["dev"]}`, write, true},
		{"DELETE /apps/web/addons/dball", "", write, false}, {"DELETE /apps/web/addons/dbdev", "", write, true},
		{"POST /p/addons", `{"name":"new","type":"redis"}`, write, false}, {"POST /p/addons", `{"name":"new","type":"redis","environment":"prod"}`, write, false},
		{"POST /p/addons", `{"name":"new","type":"redis","environment":"dev"}`, write, true},
		{"DELETE /p/addons/dball?force=true", "", write, false}, {"DELETE /p/addons/dbprod?force=true", "", write, false},
		{"DELETE /p/addons/dbdev?force=true", "", write, true},

		{"POST /p/config-sources", `{"repository":"org/new"}`, write, false},
		{"PUT /p/config-sources/SOURCE", `{"autoSync":true}`, write, false}, {"POST /p/config-sources/SOURCE/sync", "", write, false},
		{"DELETE /p/config-sources/SOURCE", "", write, false},

		{"DELETE /p", "", write, false},
		{"PUT /p", `{"displayName":"Shop","team":"t2","labels":null}`, write, true},
		{"PUT /p", `{"environments":[{"name":"dev","branch":"x"},{"name":"prod"}]}`, write, true},
		{"PUT /p", `{"environments":[{"name":"dev"},{"name":"prod"},{"name":"qa"}]}`, write, true},
		{"PUT /p", `{"environments":[{"name":"dev"},{"name":"prod","autoDeploy":true}]}`, write, false},
		{"PUT /p", `{"environments":[{"name":"dev"}]}`, write, false}, {"PUT /p", `{"environments":null}`, write, false},
		{"PUT /p", `{"labels":{"a":"b"}}`, write, false}, {"PUT /p", `{"imagePullSecrets":[{"name":"x"}]}`, write, false},
		{"PUT /p", `{"networkIsolation":{"enabled":false}}`, write, false},
		{"POST /p/environments/dev/clone", `{"name":"qa"}`, write, true},
		{"GET /p/shared-secrets/prodkeys/reveal", "", write, false}, {"GET /p/shared-secrets/keys/reveal", "", write, true},
		{"GET /p/shared-secrets/keys/reveal?environment=prod", "", write, false},
	}
	for _, verb := range []string{"sleep", "wake", "stop", "start"} {
		routes = append(routes, route{"POST /apps/web/" + verb, "", deploy, false}, route{"POST /apps/lab/" + verb, "", deploy, true},
			route{"POST /apps/anywhere/" + verb, "", deploy, false})
	}

	for i, route := range routes {
		for _, who := range []struct {
			name, id, role string
			refused        bool
		}{
			{"views prod", viewsProd, "developer", !route.inDev},
			{"deploys to prod", deploysProd, "developer", !route.inDev && !route.deploys},
			{"no role of their own on prod", everywhere, "developer", false},
			{"admin", viewsProd, "admin", false},
		} {
			h := cluster()
			method, path, _ := strings.Cut(route.call, " ")
			if strings.Contains(path, "SOURCE") {
				src := db.ConfigSource{ProjectID: shop, Provider: "github", Host: "github.com", Repository: fmt.Sprintf("org/%d-%s", i, who.name), Branch: "main"}
				if _, err := database.CreateConfigSource(ctx, &src); err != nil {
					t.Fatal(err)
				}
				path = strings.Replace(path, "SOURCE", src.ID, 1)
			}
			before := contents(h)
			w := send(h, who.id, who.role, method, path, route.body)
			if (w.Code == 403) != who.refused {
				t.Errorf("%s %s, %s: %d %s, want refused = %v", route.call, route.body, who.name, w.Code, w.Body, who.refused)
			}
			if who.refused && !strings.Contains(w.Body.String(), shop+"/prod") {
				t.Errorf("%s, %s: %s does not say where", route.call, who.name, w.Body)
			}
			if who.refused && contents(h) != before {
				t.Errorf("%s, %s: refused, and still changed something", route.call, who.name)
			}
		}
	}

	// Any copy will do for a reveal, but not one from where they may not look.
	if w := send(cluster(), viewsProd, "developer", "GET", "/p/shared-secrets/keys/reveal", ""); !strings.Contains(w.Body.String(), "value-in-dev") {
		t.Errorf("revealed %s, want the copy in dev", w.Body)
	}
	// The gate lets in somebody who maintains only the environment they copy from.
	devOnly := user("devonly", "")
	for _, set := range []error{database.AddProjectMember(ctx, shop, devOnly, "viewer"), database.SetProjectEnvRole(ctx, shop, "dev", devOnly, "maintainer")} {
		if set != nil {
			t.Fatal(set)
		}
	}
	// A role given in advance counts as well.
	if err := database.SetProjectEnvRole(ctx, shop, "live", viewsProd, "viewer"); err != nil {
		t.Fatal(err)
	}

	// The same secrets by the older route, which hides what it refuses.
	for _, method := range []string{"PUT", "DELETE"} {
		h := cluster()
		before := contents(h)
		expect(t, send(h, viewsProd, "developer", method, "/secrets/keys?namespace="+shop+"-prod", `{"data":{"A":"2"}}`), 404, "secret not found")
		if contents(h) != before {
			t.Errorf("%s changed a secret in prod", method)
		}
		if w := send(h, viewsProd, "developer", method, "/secrets/keys?namespace="+shop+"-dev", `{"data":{"A":"2"}}`); w.Code >= 300 {
			t.Errorf("%s in dev: %d %s", method, w.Code, w.Body)
		}
	}
	// The project's quota takes an owner, like the quota of one of its environments, and so
	// does the security level its apps run under.
	owner, ownerViewsProd, ownerMaintainsProd := user("owner", ""), user("ownerviews", "viewer"), user("ownermaintains", "maintainer")
	for _, id := range []string{owner, ownerViewsProd, ownerMaintainsProd} {
		if err := database.AddProjectMember(ctx, shop, id, "owner"); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, id string
		code     int
		text     string
	}{{"maintainer", everywhere, 403, "changing the quota needs owner"}, {"owner viewing prod", ownerViewsProd, 403, shop + "/prod"}, {"owner maintaining prod", ownerMaintainsProd, 403, "owner on " + shop + "/prod"}, {"owner", owner, 200, ""}} {
		h := cluster()
		t.Log("quota as", tc.name)
		expect(t, send(h, tc.id, "developer", "PUT", "/p", `{"quota":{"limitsCpu":"100"}}`), tc.code, tc.text)
		project := getObj(t, h, k8s.VestaProjectGVR, shop)
		if _, set, _ := unstructuredNestedMap(project, "spec", "quota"); set != (tc.code == 200) {
			t.Errorf("%s: quota set = %v", tc.name, set)
		}
		h = cluster()
		expect(t, send(h, tc.id, "developer", "PUT", "/p", `{"securityProfile":"legacy"}`), tc.code, strings.Replace(tc.text, "the quota", "the security level", 1))
		spec, _, _ := unstructuredNestedMap(getObj(t, h, k8s.VestaProjectGVR, shop), "spec")
		if _, set := spec["securityProfile"]; set != (tc.code == 200) {
			t.Errorf("%s: security level set = %v", tc.name, set)
		}
	}
	expect(t, send(cluster(), everywhere, "developer", "PUT", "/p", `{"quota":null,"displayName":"Shop"}`), 200, "")

	h := cluster()
	before := contents(h)
	expect(t, send(h, devOnly, "developer", "POST", "/p/environments/dev/clone", `{"name":"qa"}`), 403, shop+"/qa")
	expect(t, send(h, viewsProd, "developer", "POST", "/p/environments/dev/clone", `{"name":"live"}`), 403, shop+"/live")
	expect(t, send(h, everywhere, "developer", "DELETE", "/p/addons/bankdb?force=true", ""), 404, "add-on not found")
	expect(t, send(h, everywhere, "developer", "DELETE", "/apps/nothing", ""), 404, "app not found")
	// Bound everywhere already. Listing one environment would unbind it from the others.
	expect(t, send(h, viewsProd, "developer", "POST", "/apps/web/shared-secrets", `{"name":"all","environment":"dev"}`), 409, "every environment")
	if contents(h) != before {
		t.Error("a request that was turned down changed something")
	}
}
