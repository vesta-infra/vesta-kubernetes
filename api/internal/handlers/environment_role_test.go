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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/middleware"
	"kubernetes.getvesta.sh/api/internal/rbac"
	"kubernetes.getvesta.sh/api/internal/scope"
)

// Each of these names its environment in the body, where the route's gate cannot see it.
func TestARoleInOneEnvironmentLimitsWhatIsDoneThere(t *testing.T) {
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

	user := func(name, projectRole, prodRole string) string {
		id := fmt.Sprintf("%s-%d", name, time.Now().UnixNano())
		u, err := database.CreateUser(ctx, id+"@example.com", id, "Passw0rd-test", name, "developer")
		if err != nil {
			t.Fatal(err)
		}
		if err := database.AddProjectMember(ctx, "shop", u.ID, projectRole); err != nil {
			t.Fatal(err)
		}
		if prodRole != "" {
			if err := database.SetProjectEnvRole(ctx, "shop", "prod", u.ID, prodRole); err != nil {
				t.Fatal(err)
			}
		}
		return u.ID
	}
	everywhere := user("everywhere", "maintainer", "")
	viewsProd := user("viewsprod", "maintainer", "viewer")
	deploysProd := user("deploysprod", "maintainer", "deployer")

	apps := scope.NewResolver(func(context.Context, string) (scope.Scope, error) { return scope.Scope{Project: "shop"}, nil })
	send := func(h *Handler, userID, role, method, path, body string) *httptest.ResponseRecorder {
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Set("role", role); c.Set("userId", userID) })
		deploy := middleware.RequireAccess(database, apps, rbac.ActionDeploy)
		r.POST("/apps/:appId/deploy", deploy, h.DeployApp)
		r.GET("/apps/:appId/deployments/:deployId", deploy, h.GetDeployStatus)
		r.POST("/apps/:appId/rollback", deploy, h.RollbackApp)
		r.POST("/apps/:appId/restart", deploy, h.RestartApp)
		r.POST("/apps/:appId/scale", deploy, h.ScaleApp)
		r.POST("/apps/:appId/files/write", middleware.RequireAccess(database, apps, rbac.ActionSecrets), h.WritePodFile)
		r.POST("/apps/:appId/builds", deploy, h.TriggerBuild)
		r.POST("/apps/:appId/cronjobs/:name/trigger", deploy, h.TriggerCronJob)
		write := middleware.RequireAccess(database, apps, rbac.ActionWrite)
		r.PUT("/apps/:appId/rate-limits", write, h.UpdateRateLimits)
		r.PUT("/apps/:appId/middlewares", write, h.UpdateAppMiddlewares)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, "/apps/web/"+path, strings.NewReader(body)))
		return w
	}

	for path, route := range map[string]struct {
		method, body  string
		deployerCanDo bool
	}{
		"deploy":                {"POST", `"tag":"new"`, true},
		"rollback":              {"POST", `"version":2`, true},
		"restart":               {"POST", `"x":1`, true},
		"scale":                 {"POST", `"replicas":4`, true},
		"builds":                {"POST", `"x":1`, true},
		"cronjobs/tidy/trigger": {"POST", `"x":1`, true},
		"files/write":           {"POST", `"pod":"web-1","path":"/a","content":"x"`, false},
		"rate-limits":           {"PUT", `"limits":{"nginx.ingress.kubernetes.io/limit-rps":"5"}`, false},
		"middlewares":           {"PUT", `"middlewares":[]`, false},
	} {
		for _, tc := range []struct {
			name, user, role, env string
			refused               bool
		}{
			{"viewer on prod, in prod", viewsProd, "developer", "prod", true},
			{"viewer on prod, in dev", viewsProd, "developer", "dev", false},
			{"no role of their own on prod", everywhere, "developer", "prod", false},
			{"deployer on prod, in prod", deploysProd, "developer", "prod", !route.deployerCanDo},
			{"admin", viewsProd, "admin", "prod", false},
		} {
			h := newEnvHandler(t, releasedApp(t))
			h.DB = database
			h.K8s.Clientset = k8sfake.NewSimpleClientset()
			before, _ := json.Marshal(getObj(t, h, k8s.VestaAppGVR, "web"))
			w := send(h, tc.user, tc.role, route.method, path, `{"environment":"`+tc.env+`",`+route.body+`}`)
			// What is allowed may still fail for want of a cluster; only a refusal is 403.
			if (w.Code == 403) != tc.refused {
				t.Errorf("%s, %s: %d %s, want refused = %v", path, tc.name, w.Code, w.Body, tc.refused)
			}
			after, _ := json.Marshal(getObj(t, h, k8s.VestaAppGVR, "web"))
			if tc.refused && string(before) != string(after) {
				t.Errorf("%s, %s: refused, and still changed the app", path, tc.name)
			}
		}
	}

	// Following a deploy takes the same role as making one.
	for user, code := range map[string]int{viewsProd: 403, deploysProd: 200} {
		h := newEnvHandler(t, releasedApp(t))
		h.DB = database
		h.K8s.Clientset = k8sfake.NewSimpleClientset()
		expect(t, send(h, user, "developer", "GET", "deployments/d1?environment=prod&tag=p1", ""), code, "")
	}

	// Scale may leave the environment out when there is only one.
	h := newEnvHandler(t, scalableApp(t, `{"project": "shop", "environments": [{"name": "prod", "replicas": 1}]}`))
	h.DB = database
	expect(t, send(h, viewsProd, "developer", "POST", "scale", `{"replicas":4}`), 403, "shop/prod")
}

func TestScheduledDeploymentsStayInsideTheProjectAndRole(t *testing.T) {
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
	user := func(name, prodRole string) string {
		id := fmt.Sprintf("%s-%d", name, stamp)
		u, err := database.CreateUser(ctx, id+"@example.com", id, "Passw0rd-test", name, "developer")
		if err != nil {
			t.Fatal(err)
		}
		if err := database.AddProjectMember(ctx, shop, u.ID, "deployer"); err != nil {
			t.Fatal(err)
		}
		if prodRole != "" {
			if err := database.SetProjectEnvRole(ctx, shop, "prod", u.ID, prodRole); err != nil {
				t.Fatal(err)
			}
		}
		return u.ID
	}
	deployer, viewsProd := user("deployer", ""), user("viewsprod", "viewer")

	app := func(name, project string) *unstructured.Unstructured {
		return resource("VestaApp", name, obj{}, obj{"project": project, "image": obj{"repository": "r/x", "tag": "1"},
			"environments": []interface{}{obj{"name": "dev"}, obj{"name": "prod"}}})
	}
	h := newEnvHandler(t, app("web", shop), app("vault", bank))
	h.DB = database
	send := func(userID, method, path, body string) *httptest.ResponseRecorder {
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Set("role", "developer"); c.Set("userId", userID) })
		gate := middleware.RequireAccess(database, nil, rbac.ActionDeploy)
		r.POST("/projects/:projectId/scheduled-deployments", gate, h.CreateScheduledDeployment)
		r.DELETE("/projects/:projectId/scheduled-deployments/:deploymentId", gate, h.CancelScheduledDeployment)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, "/projects/"+shop+"/scheduled-deployments"+path, strings.NewReader(body)))
		return w
	}

	due := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	for _, tc := range []struct {
		name, user, app, env string
		code                 int
	}{
		{"own project", deployer, "web", "prod", 201},
		{"another project's app", deployer, "vault", "prod", 404},
		{"no such app", deployer, "nothing", "prod", 404},
		{"no such environment", deployer, "web", "nope", 400},
		{"every environment", deployer, "web", "", 201},
		{"viewer on prod, in prod", viewsProd, "web", "prod", 403},
		{"viewer on prod, in dev", viewsProd, "web", "dev", 201},
		{"viewer on prod, every environment", viewsProd, "web", "", 403},
	} {
		w := send(tc.user, "POST", "", `{"appId":"`+tc.app+`","environment":"`+tc.env+`","image":"evil/x","tag":"1","scheduledAt":"`+due+`"}`)
		if w.Code != tc.code {
			t.Errorf("%s: %d %s, want %d", tc.name, w.Code, w.Body, tc.code)
		}
	}
	if items, err := database.ListScheduledDeployments(ctx, shop); err != nil || len(items) != 3 {
		t.Errorf("stored %d, %v; a refused one must not be stored", len(items), err)
	}

	pending := func(project, appID, env string) string {
		sd := &db.ScheduledDeployment{AppID: appID, ProjectID: project, Environment: env, Tag: "1", ScheduledAt: time.Now().Add(time.Hour)}
		if err := database.CreateScheduledDeployment(ctx, sd); err != nil {
			t.Fatal(err)
		}
		return sd.ID
	}
	for _, tc := range []struct {
		name, user, project, app, env string
		code                          int
		status                        string
	}{
		{"own", deployer, shop, "web", "prod", 200, "cancelled"},
		{"another project's", deployer, bank, "vault", "prod", 404, "pending"},
		{"viewer on prod", viewsProd, shop, "web", "prod", 403, "pending"},
		{"of a deleted app", deployer, shop, "gone", "", 200, "cancelled"},
	} {
		id := pending(tc.project, tc.app, tc.env)
		if w := send(tc.user, "DELETE", "/"+id, ""); w.Code != tc.code {
			t.Errorf("cancel, %s: %d %s, want %d", tc.name, w.Code, w.Body, tc.code)
		}
		if sd, err := database.GetScheduledDeployment(ctx, tc.project, id); err != nil || sd.Status != tc.status {
			t.Errorf("cancel, %s: left %+v, %v, want %s", tc.name, sd, err, tc.status)
		}
	}
}

func TestABuildIsReachedOnlyThroughItsOwnApp(t *testing.T) {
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
	var id string
	if err := database.QueryRowContext(ctx, `INSERT INTO builds (app_id, project_id, environment, status, strategy, branch, repository, image, job_name)
		VALUES ('vault', 'bank', 'prod', 'running', 'dockerfile', 'main', 'r', 'i', 'j') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = database.ExecContext(ctx, `DELETE FROM builds WHERE id = $1`, id) }()
	h := newEnvHandler(t)
	h.DB = database
	h.K8s.Clientset = k8sfake.NewSimpleClientset()
	send := func(role, method, app, action string) *httptest.ResponseRecorder {
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Set("role", role); c.Set("userId", "u") })
		r.GET("/apps/:appId/builds/:buildId", h.GetBuild)
		r.GET("/apps/:appId/builds/:buildId/logs", h.GetBuildLogs)
		r.POST("/apps/:appId/builds/:buildId/cancel", h.CancelBuild)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, "/apps/"+app+"/builds/"+id+action, nil))
		return w
	}
	expect(t, send("developer", "GET", "web", ""), 404, "build not found")
	expect(t, send("developer", "GET", "vault", ""), 200, id)
	expect(t, send("developer", "GET", "web", "/logs"), 404, "build not found")
	expect(t, send("developer", "GET", "vault", "/logs"), 200, id)
	expect(t, send("developer", "POST", "web", "/cancel"), 404, "build not found")
	expect(t, send("viewer", "POST", "vault", "/cancel"), 403, "bank/prod")
	expect(t, send("developer", "POST", "vault", "/cancel"), 500, "failed to cancel build job") // allowed; there is no job here
}
