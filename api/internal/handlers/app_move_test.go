package handlers

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/k8s"
)

func moveHandler(t *testing.T) *Handler {
	t.Helper()
	stored := func(kind, name string, spec map[string]interface{}) runtime.Object {
		return &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "kubernetes.getvesta.sh/v1alpha1", "kind": kind,
			"metadata": map[string]interface{}{"name": name, "namespace": vestaSystemNS}, "spec": spec}}
	}
	return newEnvHandler(t, stored("VestaProject", "shop", map[string]interface{}{}), stored("VestaProject", "bank", map[string]interface{}{}),
		stored("VestaApp", "web", map[string]interface{}{"project": "shop", "securityProfile": "old"}))
}

func updateWeb(h *Handler, role, userID, body string) *httptest.ResponseRecorder {
	return appRequest(h, role, userID, "PUT", "/apps/web", body)
}

// appRequest is sent as somebody the route's own gate has let through.
func appRequest(h *Handler, role, userID, method, path, body string) *httptest.ResponseRecorder {
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", role); c.Set("userId", userID) })
	r.PUT("/apps/:appId", h.UpdateApp)
	r.POST("/apps/:appId/clone", h.CloneApp)
	r.POST("/templates/:id/deploy", h.DeployTemplate)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

func webApp(t *testing.T, h *Handler) string {
	t.Helper()
	o, err := h.K8s.GetResource(context.Background(), k8s.VestaAppGVR, vestaSystemNS, "web")
	if err != nil {
		t.Fatal(err)
	}
	project, _, _ := unstructured.NestedString(o.Object, "spec", "project")
	profile, _, _ := unstructured.NestedString(o.Object, "spec", "securityProfile")
	return project + "/" + profile
}

func TestMovingAnAppNeedsAccessToTheOtherProject(t *testing.T) {
	for name, tc := range map[string]struct {
		role, project string
		code          int
		want          string
	}{
		"no change":             {"viewer", `"shop"`, 200, "shop/new"},
		"no access":             {"viewer", `"bank"`, 403, "shop/old"},
		"no access, no project": {"viewer", `"nowhere"`, 403, "shop/old"},
		"admin":                 {"admin", `"bank"`, 200, "bank/new"},
		"no such project":       {"admin", `"nowhere"`, 404, "shop/old"},
		"removed":               {"admin", `null`, 400, "shop/old"},
		"empty":                 {"admin", `""`, 400, "shop/old"},
		"not a name":            {"admin", `{"a":1}`, 400, "shop/old"},
		// Until per-project permissions are turned on, a developer may work in every project.
		"developer without project permissions": {"developer", `"bank"`, 200, "bank/new"},
	} {
		t.Run(name, func(t *testing.T) {
			h := moveHandler(t)
			expect(t, updateWeb(h, tc.role, "u", `{"securityProfile":"new","project":`+tc.project+`}`), tc.code, "")
			if got := webApp(t, h); got != tc.want {
				t.Errorf("app is %s, want %s", got, tc.want)
			}
		})
	}
	h := moveHandler(t)
	expect(t, updateWeb(h, "viewer", "u", `{"securityProfile":"new"}`), 200, "")
	if got := webApp(t, h); got != "shop/new" {
		t.Errorf("an update that names no project left %s", got)
	}
}

// Everything a refused request could have left behind.
func appsAndSecrets(t *testing.T, h *Handler) string {
	t.Helper()
	var out []string
	for _, gvr := range []schema.GroupVersionResource{k8s.VestaAppGVR, k8s.VestaSecretGVR} {
		list, err := h.K8s.ListResources(context.Background(), gvr, "", "")
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range list.Items {
			project, _, _ := unstructured.NestedString(o.Object, "spec", "project")
			out = append(out, project+"/"+o.GetName())
		}
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func TestCloningAnAppNeedsAccessToTheOtherProject(t *testing.T) {
	const before = "shop/web"
	for name, tc := range map[string]struct {
		role, project string
		code          int
		want          string
	}{
		"in place":               {"viewer", ``, 201, "shop/copy shop/web"},
		"naming its own project": {"viewer", `,"project":"shop"`, 201, "shop/copy shop/web"},
		"no access":              {"viewer", `,"project":"bank"`, 403, before},
		"no access, no project":  {"viewer", `,"project":"nowhere"`, 403, before},
		"no such project":        {"admin", `,"project":"nowhere"`, 404, before},
		"admin":                  {"admin", `,"project":"bank"`, 201, "bank/copy shop/web"},
	} {
		t.Run(name, func(t *testing.T) {
			h := moveHandler(t)
			expect(t, appRequest(h, tc.role, "u", "POST", "/apps/web/clone", `{"name":"copy"`+tc.project+`}`), tc.code, "")
			if got := appsAndSecrets(t, h); got != tc.want {
				t.Errorf("left %s, want %s", got, tc.want)
			}
		})
	}
}

func TestDeployingATemplateNeedsAccessToTheProject(t *testing.T) {
	for name, tc := range map[string]struct {
		role, project string
		code, created int
	}{
		"no access":             {"viewer", "bank", 403, 0},
		"no access, no project": {"viewer", "nowhere", 403, 0},
		"no such project":       {"admin", "nowhere", 404, 0},
		"admin":                 {"admin", "bank", 201, 2}, // the app and its password
	} {
		t.Run(name, func(t *testing.T) {
			api := &fakeAPI{}
			w := deployTemplate(t, api, tc.role, "postgres", `{"name":"copy","environments":["dev"],"project":"`+tc.project+`"}`)
			if w.Code != tc.code || len(api.objects) != tc.created {
				t.Errorf("%d %s, created %d objects", w.Code, w.Body, len(api.objects))
			}
		})
	}
}

func TestMovingAnAppFollowsProjectPermissions(t *testing.T) {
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

	for bankRole, allowed := range map[string]bool{"": false, "viewer": false, "deployer": false, "maintainer": true} {
		id := fmt.Sprintf("mover%s-%d", bankRole, time.Now().UnixNano())
		u, err := database.CreateUser(ctx, id+"@example.com", id, "Passw0rd-test", id, "developer")
		if err != nil {
			t.Fatal(err)
		}
		if err := database.AddProjectMember(ctx, "shop", u.ID, "maintainer"); err != nil {
			t.Fatal(err)
		}
		if bankRole != "" {
			if err := database.AddProjectMember(ctx, "bank", u.ID, bankRole); err != nil {
				t.Fatal(err)
			}
		}
		for _, try := range []struct {
			method, path, body string
			ok                 int
		}{
			{"PUT", "/apps/web", `{"project":"bank"}`, 200},
			{"POST", "/apps/web/clone", `{"name":"copy","project":"bank"}`, 201},
			{"POST", "/templates/postgres/deploy", `{"name":"copy","environments":["dev"],"project":"bank"}`, 201},
		} {
			want := 403
			if allowed {
				want = try.ok
			}
			h := moveHandler(t)
			if strings.HasPrefix(try.path, "/templates/") {
				h = fakeAPIHandler(t, &fakeAPI{})
			}
			h.DB = database
			if w := appRequest(h, "developer", u.ID, try.method, try.path, try.body); w.Code != want {
				t.Errorf("%q in bank, %s: %d %s, want %d", bankRole, try.path, w.Code, w.Body, want)
			}
		}
	}
}
