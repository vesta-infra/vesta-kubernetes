package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/k8s"
)

// Log drains and middlewares are named by routes that say nothing about whose logs or whose
// apps they touch. The user here maintains shop, except for production, which they view.
func TestDrainsAndMiddlewaresTakeAccessToWhatTheyTouch(t *testing.T) {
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
	shop, bank := fmt.Sprintf("shop-%d", stamp), fmt.Sprintf("bank-%d", stamp)
	user := func(name string) string {
		id := fmt.Sprintf("%s-%d", name, stamp)
		u, err := database.CreateUser(ctx, id+"@example.com", id, "Passw0rd-test", name, "developer")
		if err != nil {
			t.Fatal(err)
		}
		if err := database.AddProjectMember(ctx, shop, u.ID, "maintainer"); err != nil {
			t.Fatal(err)
		}
		return u.ID
	}
	everywhere, viewsProd := user("drain-all"), user("drain-dev")
	if err := database.SetProjectEnvRole(ctx, shop, "prod", viewsProd, "viewer"); err != nil {
		t.Fatal(err)
	}

	list := func(names ...string) []interface{} {
		out := []interface{}{}
		for _, n := range names {
			out = append(out, obj{"name": n})
		}
		return out
	}
	drain := func(scope obj) obj {
		scope["type"], scope["http"] = "http", obj{"uri": "https://logs.example.com/?token=hidden"}
		return scope
	}
	mw := func(scope obj) obj {
		scope["type"], scope["headers"] = "headers", obj{"customRequestHeaders": obj{"X-Token": "hidden"}}
		return scope
	}
	attached := func(project string, envs []interface{}, names ...interface{}) obj {
		return obj{"project": project, "environments": envs, "ingress": obj{"middlewares": names}}
	}
	cluster := func() *Handler {
		devOnly := list("dev", "prod")
		devOnly[1].(obj)["ingress"] = obj{"middlewares": []interface{}{}}
		dashboard := resource("Ingress", "vesta-ui", obj{"app.kubernetes.io/part-of": "vesta", "app.kubernetes.io/component": uiIngressComponent}, obj{})
		dashboard.SetAPIVersion("networking.k8s.io/v1")
		dashboard.SetNamespace(ReleaseNamespace())
		dashboard.SetAnnotations(map[string]string{dashboardMiddlewaresAnnotation: "guard"})
		h := newEnvHandler(t, dashboard, resource("VestaMiddleware", "guard", obj{}, mw(obj{})),
			resource("VestaProject", shop, obj{}, obj{"environments": list("dev", "prod")}),
			resource("VestaProject", bank, obj{}, obj{"environments": list("dev")}),
			resource("VestaLogDrain", "all", obj{}, drain(obj{})),
			resource("VestaLogDrain", "shop", obj{}, drain(obj{"project": shop})),
			resource("VestaLogDrain", "shopdev", obj{}, drain(obj{"projects": []interface{}{shop}, "environment": "dev"})),
			resource("VestaLogDrain", "bank", obj{}, drain(obj{"project": bank})),
			resource("VestaLogDrain", "both", obj{}, drain(obj{"project": shop, "projects": []interface{}{bank}, "environment": "dev"})),
			resource("VestaMiddleware", "free", obj{}, mw(obj{})),
			resource("VestaMiddleware", "ondev", obj{}, mw(obj{})),
			resource("VestaMiddleware", "onprod", obj{}, mw(obj{})),
			resource("VestaMiddleware", "oneverything", obj{}, mw(obj{})),
			resource("VestaMiddleware", "onbank", obj{}, mw(obj{})),
			resource("VestaMiddleware", "banks", obj{}, mw(obj{"project": bank})),
			resource("VestaMiddleware", "shops", obj{}, mw(obj{"project": shop})),
			resource("VestaApp", "web", obj{}, attached(shop, devOnly, "ondev")),
			resource("VestaApp", "api", obj{}, attached(shop, list("dev", "prod"), "onprod")),
			resource("VestaApp", "anywhere", obj{}, obj{"project": shop, "ingress": obj{"middlewares": []interface{}{"oneverything"}}}),
			resource("VestaApp", "ledger", obj{}, attached(bank, list("dev"), "onbank", "missing")),
		)
		h.DB = database
		h.K8s.Clientset = k8sfake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: drainSecretName("new"), Namespace: vestaSystemNS},
			Data: map[string][]byte{"AUTH": []byte("somebody-elses")}})
		return h
	}
	contents := func(h *Handler) string {
		var out strings.Builder
		for _, gvr := range []schema.GroupVersionResource{k8s.VestaLogDrainGVR, k8s.VestaMiddlewareGVR, k8s.VestaAppGVR} {
			items, err := h.K8s.Dynamic.Resource(gvr).List(ctx, metav1.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			_ = json.NewEncoder(&out).Encode(items.Items)
		}
		secrets, _ := h.K8s.Clientset.CoreV1().Secrets("").List(ctx, metav1.ListOptions{})
		_ = json.NewEncoder(&out).Encode(secrets.Items)
		return out.String()
	}
	send := func(h *Handler, userID, role, call, body string) *httptest.ResponseRecorder {
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Set("role", role); c.Set("userId", userID) })
		r.GET("/drains", h.ListLogDrains)
		r.GET("/drains/:name", h.GetLogDrain)
		r.POST("/drains", h.CreateLogDrain)
		r.PUT("/drains/:name", h.UpdateLogDrain)
		r.DELETE("/drains/:name", h.DeleteLogDrain)
		r.GET("/mw", h.ListMiddlewares)
		r.GET("/mw/:name", h.GetMiddleware)
		r.POST("/mw", h.CreateMiddleware)
		r.PUT("/mw/:name", h.UpdateMiddleware)
		r.DELETE("/mw/:name", h.DeleteMiddleware)
		r.PUT("/apps/:appId/middlewares", h.UpdateAppMiddlewares)
		r.PUT("/apps/:appId", h.UpdateApp)
		r.POST("/apps", func(c *gin.Context) {
			c.Params = append(c.Params, gin.Param{Key: "projectId", Value: shop})
			h.CreateApp(c)
		})
		method, path, _ := strings.Cut(call, " ")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}

	dr := func(scope string) string {
		return `{"name":"new","type":"http","config":{"uri":"https://elsewhere.example.com"}` + strings.NewReplacer("SHOP", shop, "BANK", bank).Replace(scope) + `}`
	}
	md := func(scope string) string {
		return `{"name":"new","type":"headers","config":{"frameDeny":true}` + strings.NewReplacer("SHOP", shop, "BANK", bank).Replace(scope) + `}`
	}
	for _, tc := range []struct {
		call, body  string
		maint, some int // for who maintains all of shop, and who only views its production
		admin       int
	}{
		{"POST /drains", dr(``), 403, 403, 201},
		{"POST /drains", dr(`,"project":"BANK"`), 403, 403, 201},
		{"POST /drains", dr(`,"project":"SHOP","projects":["BANK"]`), 403, 403, 201},
		{"POST /drains", dr(`,"project":"SHOP"`), 201, 403, 201},
		{"POST /drains", dr(`,"project":"SHOP","environment":"prod"`), 201, 403, 201},
		{"POST /drains", dr(`,"projects":["SHOP"],"environment":"dev"`), 201, 201, 201},
		{"POST /drains", dr(`,"project":"*"`), 403, 403, 400},
		{"POST /drains", dr(`,"project":"SHOP","environment":"*"`), 400, 400, 400},
		{"POST /drains", dr(`,"project":"SHOP","environment":"dev","app":"*"`), 400, 400, 400},
		{"POST /drains", dr(`,"app":"web"`), 201, 403, 201},
		{"POST /drains", dr(`,"app":"ledger"`), 403, 403, 201},
		{"POST /drains", dr(`,"app":"nothing"`), 403, 403, 201},
		{"PUT /drains/all", dr(`,"project":"SHOP"`), 403, 403, 200},
		{"PUT /drains/bank", dr(`,"project":"SHOP"`), 404, 404, 200},
		{"PUT /drains/both", dr(`,"project":"SHOP","environment":"dev"`), 403, 403, 200},
		{"PUT /drains/shop", dr(`,"project":"SHOP"`), 200, 403, 200},
		{"PUT /drains/shop", dr(``), 403, 403, 200},
		{"PUT /drains/shopdev", dr(`,"project":"SHOP","environment":"dev"`), 200, 200, 200},
		{"PUT /drains/shopdev", dr(`,"project":"SHOP"`), 200, 403, 200},
		{"DELETE /drains/all", "", 403, 403, 200}, {"DELETE /drains/bank", "", 404, 404, 200}, {"DELETE /drains/both", "", 403, 403, 200},
		{"DELETE /drains/shop", "", 200, 403, 200}, {"DELETE /drains/shopdev", "", 200, 200, 200}, {"DELETE /drains/nothing", "", 404, 404, 404},

		{"POST /mw", md(``), 201, 201, 201},
		{"POST /mw", md(`,"project":"SHOP"`), 201, 201, 201},
		{"POST /mw", md(`,"project":"SHOP","environment":"prod"`), 201, 403, 201},
		{"POST /mw", md(`,"project":"BANK"`), 403, 403, 201},
		{"POST /mw", strings.Replace(md(``), "new", "missing", 1), 403, 403, 201},
		{"PUT /mw/free", md(``), 200, 200, 200}, {"PUT /mw/free", md(`,"project":"BANK"`), 403, 403, 200},
		{"PUT /mw/ondev", md(``), 200, 200, 200}, {"PUT /mw/onprod", md(``), 200, 403, 200},
		{"PUT /mw/oneverything", md(``), 200, 403, 200}, {"PUT /mw/onbank", md(``), 403, 403, 200},
		{"PUT /mw/banks", md(``), 404, 404, 200}, {"PUT /mw/shops", md(``), 200, 200, 200},
		{"PUT /mw/ondev", md(`,"project":"SHOP"`), 200, 200, 200}, {"PUT /mw/ondev", md(`,"project":"BANK"`), 403, 403, 409},
		{"PUT /mw/ondev", md(`,"project":"SHOP","app":"api"`), 409, 409, 409}, {"PUT /mw/onbank", md(`,"project":"SHOP"`), 403, 403, 409},
		{"DELETE /mw/guard", "", 403, 403, 409},
		{"DELETE /mw/free", "", 200, 200, 200}, {"DELETE /mw/onprod", "", 409, 403, 409}, {"DELETE /mw/oneverything", "", 409, 403, 409},
		{"DELETE /mw/onprod?force=true", "", 200, 403, 200}, {"DELETE /mw/ondev?force=true", "", 200, 200, 200},
		{"DELETE /mw/onbank?force=true", "", 403, 403, 200}, {"DELETE /mw/banks", "", 404, 404, 200}, {"DELETE /mw/nothing", "", 404, 404, 404},

		// Limited to another project, which holds for administrators too.
		{"PUT /apps/web/middlewares", `{"environment":"dev","middlewares":["shops","free"]}`, 200, 200, 200},
		{"PUT /apps/web/middlewares", `{"environment":"dev","middlewares":["banks"]}`, 400, 400, 400},
		{"PUT /apps/web", `{"ingress":{"middlewares":["banks"]}}`, 400, 403, 400},
		{"PUT /apps/web", `{"ingress":{"middlewares":["free"]}}`, 200, 403, 200},
		{"POST /apps", `{"name":"new","runtime":{"port":80},"environments":[{"name":"dev","ingress":{"middlewares":["banks"]}}]}`, 400, 400, 400},
		{"POST /apps", `{"name":"new","runtime":{"port":80},"environments":[{"name":"dev","ingress":{"middlewares":["shops"]}}]}`, 201, 201, 201},
	} {
		for _, who := range []struct {
			name, id, role string
			want           int
		}{{"maintainer", everywhere, "developer", tc.maint}, {"views prod", viewsProd, "developer", tc.some}, {"admin", viewsProd, "admin", tc.admin}} {
			h := cluster()
			before := contents(h)
			w := send(h, who.id, who.role, tc.call, tc.body)
			if w.Code != who.want {
				t.Errorf("%s %s, %s: %d %s, want %d", tc.call, tc.body, who.name, w.Code, w.Body, who.want)
			}
			if after := contents(h); (after == before) != (who.want >= 300) {
				t.Errorf("%s %s, %s: answered %d, changed = %v", tc.call, tc.body, who.name, w.Code, after != before)
			} else if who.want == 201 && strings.HasPrefix(tc.call, "POST /drains") && strings.Contains(after, "c29tZWJvZHktZWxzZXM=") {
				t.Errorf("%s: the new drain was given an earlier drain's credential", tc.call)
			}
			if strings.HasPrefix(tc.call, "POST /drains") && who.want == 201 && strings.Contains(tc.body, `"app":"web"`) && !strings.Contains(w.Body.String(), `"project":"`+shop+`"`) {
				t.Errorf("a drain for one app is not limited to its project: %s", w.Body)
			}
			if who.want == 403 && who.role == "developer" && !strings.Contains(tc.body, "bank") && strings.Contains(w.Body.String(), "ledger") {
				t.Errorf("%s names an app they cannot see: %s", tc.call, w.Body)
			}
		}
	}

	// What each may see. A star marks one shown with its settings.
	for _, tc := range []struct{ name, id, role, drains, middlewares string }{
		{"maintainer", everywhere, "developer", "all both shop* shopdev*", "free* guard onbank ondev* oneverything* onprod* shops*"},
		{"views prod", viewsProd, "developer", "all both shop shopdev*", "free* guard onbank ondev* oneverything onprod shops*"},
		{"admin", viewsProd, "admin", "all* bank* both* shop* shopdev*", "banks* free* guard* onbank* ondev* oneverything* onprod* shops*"},
		{"viewer", "", "viewer", "all", "free guard onbank ondev oneverything onprod"},
	} {
		for path, want := range map[string]string{"drains": tc.drains, "mw": tc.middlewares} {
			h := cluster()
			var answer map[string][]obj
			if err := json.Unmarshal(send(h, tc.id, tc.role, "GET /"+path, "").Body.Bytes(), &answer); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, items := range answer {
				for _, item := range items {
					name := item["name"].(string)
					one := send(h, tc.id, tc.role, "GET /"+path+"/"+name, "")
					shown := strings.Contains(fmt.Sprint(item), "hidden")
					if one.Code != 200 || strings.Contains(one.Body.String(), "hidden") != shown || item["canEdit"] != shown {
						t.Errorf("%s, %s %s: %v and on its own %d %s", tc.name, path, name, item, one.Code, one.Body)
					}
					if shown {
						name += "*"
					}
					got = append(got, name)
				}
			}
			if strings.Join(got, " ") != want {
				t.Errorf("%s sees %s %v, want %s", tc.name, path, got, want)
			}
		}
	}
	expect(t, send(cluster(), everywhere, "developer", "GET /drains/bank", ""), 404, "not found")
	expect(t, send(cluster(), everywhere, "developer", "GET /mw/banks", ""), 404, "not found")
}

// Every drain shares one configuration file, which also holds the way to their credentials.
func TestDrainSettingsCannotAddConfiguration(t *testing.T) {
	for name, config := range map[string]obj{
		"line break":           {"uri": "https://a.example.com", "format": "json\n[OUTPUT]\n    Name http\n    Match *"},
		"carriage return":      {"uri": "https://a.example.com", "format": "json\r"},
		"in a header":          {"uri": "https://a.example.com", "headers": obj{"X-A": "1\n[OUTPUT]"}},
		"in a header name":     {"uri": "https://a.example.com", "headers": obj{"X-A\n[OUTPUT]": "1"}},
		"in a list":            {"uri": "https://a.example.com", "other": []interface{}{"${VESTA_DRAIN_BANK_AUTH}"}},
		"another's credential": {"uri": "https://a.example.com", "headers": obj{"X-A": "${VESTA_DRAIN_BANK_AUTH}"}},
	} {
		if err := validateLogDrain(logDrainRequest{Name: "d", Type: "http", Config: config}); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := validateLogDrain(logDrainRequest{Name: "d", Type: "http", Config: obj{"uri": "https://a.example.com", "headers": obj{"X-A": "$vesta_app"}}}); err != nil {
		t.Errorf("an ordinary setting was refused: %v", err)
	}
}
