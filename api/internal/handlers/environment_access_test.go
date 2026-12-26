package handlers

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/middleware"
	"kubernetes.getvesta.sh/api/internal/rbac"
	"kubernetes.getvesta.sh/api/internal/scope"
)

// Lives here rather than beside the gate because permissions are one setting in a shared
// database: tests that turn it on must not run at the same time, and packages do.
func TestEnvironmentInTheQueryDoesNotWidenAccess(t *testing.T) {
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

	project := fmt.Sprintf("shop-%d", time.Now().UnixNano())
	user := func(name, projectRole, env, envRole string) string {
		id := fmt.Sprintf("%s-%d", name, time.Now().UnixNano())
		u, err := database.CreateUser(ctx, id+"@example.com", id, "Passw0rd-test", name, "developer")
		if err != nil {
			t.Fatal(err)
		}
		if projectRole != "" {
			if err := database.AddProjectMember(ctx, project, u.ID, projectRole); err != nil {
				t.Fatal(err)
			}
		}
		if err := database.SetProjectEnvRole(ctx, project, env, u.ID, envRole); err != nil {
			t.Fatal(err)
		}
		return u.ID
	}
	devOnly := user("devonly", "", "dev", "owner")
	raised := user("raised", "viewer", "dev", "maintainer")
	lowered := user("lowered", "maintainer", "prod", "viewer")

	apps := scope.NewResolver(func(context.Context, string) (scope.Scope, error) { return scope.Scope{Project: project}, nil })
	for _, tc := range []struct {
		name, user, path string
		code             int
	}{
		// The hole: a role in dev, used on the whole app or project.
		{"dev owner, whole app", devOnly, "/apps/web?environment=dev", 403},
		{"dev owner, whole project", devOnly, "/projects/" + project + "?environment=dev", 403},
		{"dev maintainer, whole app", raised, "/apps/web?environment=dev", 403},
		{"given twice", raised, "/apps/web?environment=dev&environment=prod", 403},

		{"dev owner, in dev", devOnly, "/apps/web/exec?environment=dev", 200},
		{"dev owner, in prod", devOnly, "/apps/web/exec?environment=prod", 403},
		{"dev owner, nowhere", devOnly, "/apps/web/exec", 403},
		{"dev maintainer, in dev", raised, "/apps/web/exec?environment=dev", 200},
		{"dev maintainer, in prod", raised, "/apps/web/exec?environment=prod", 403},

		// The path names what the handler works on, whatever the query adds.
		{"dev owner, dev in the path", devOnly, "/apps/web/envs/dev", 200},
		{"dev owner, prod in the path", devOnly, "/apps/web/envs/prod?environment=dev", 403},

		{"either gate, dev in the path", devOnly, "/apps/web/envs/dev/exec", 200},
		{"either gate, prod in the path", devOnly, "/apps/web/envs/prod/exec?environment=dev", 403},

		{"project maintainer", lowered, "/apps/web", 200},
		{"project maintainer, naming dev", lowered, "/apps/web?environment=dev", 200},
		{"still a viewer in prod", lowered, "/apps/web?environment=prod", 403},
		{"still a viewer in prod's terminal", lowered, "/apps/web/exec?environment=prod", 403},
	} {
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Set("role", "developer"); c.Set("userId", tc.user) })
		ok := func(c *gin.Context) { c.Status(200) }
		whole := middleware.RequireAccess(database, apps, rbac.ActionWrite)
		r.GET("/apps/:appId", whole, ok)
		r.GET("/projects/:projectId", whole, ok)
		r.GET("/apps/:appId/envs/:env", whole, ok)
		inEnv := middleware.RequireEnvironmentAccess(database, apps, rbac.ActionSecrets)
		r.GET("/apps/:appId/exec", inEnv, ok)
		r.GET("/apps/:appId/envs/:env/exec", inEnv, ok)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != tc.code {
			t.Errorf("%s: %d %s, want %d", tc.name, w.Code, w.Body, tc.code)
		}
	}
}
