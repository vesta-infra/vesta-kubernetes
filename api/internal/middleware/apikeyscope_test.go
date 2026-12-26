package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// scopeRouter serves a handful of real route patterns behind RequireAPIKeyScope, with the
// caller's auth type and scopes injected the way AuthRequired sets them.
func scopeRouter(authType string, scopes []string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	auth := r.Group("/api/v1")
	auth.Use(func(c *gin.Context) {
		c.Set("authType", authType)
		if scopes != nil {
			c.Set("tokenScopes", scopes)
		}
		c.Next()
	}, RequireAPIKeyScope())

	ok := func(c *gin.Context) { c.Status(http.StatusOK) }
	for _, rt := range []struct{ method, path string }{
		{"GET", "/apps/:appId"},
		{"PUT", "/apps/:appId"},
		{"POST", "/projects"},
		{"DELETE", "/projects/:projectId"},
		{"POST", "/apps/:appId/deploy"},
		{"GET", "/apps/:appId/envs/:env/secrets/reveal"},
		{"GET", "/apps/:appId/exec"},
		{"POST", "/auth/tokens"},
		{"GET", "/auth/tokens"},
		{"PUT", "/users/me/password"},
		{"GET", "/users/me"},
		{"POST", "/auth/mfa/totp/enroll"},
		{"PUT", "/settings/rbac"},
		{"GET", "/cluster/objects"},
	} {
		auth.Handle(rt.method, rt.path, ok)
	}
	return r
}

func TestRequireAPIKeyScope(t *testing.T) {
	cases := []struct {
		name   string
		scopes []string
		method string
		path   string
		want   int
	}{
		// The holes this closes: none of these routes checked scopes before.
		{"read key cannot mint keys", []string{"read"}, "POST", "/api/v1/auth/tokens", 403},
		{"read key cannot list keys", []string{"read"}, "GET", "/api/v1/auth/tokens", 403},
		{"read key cannot reveal secrets", []string{"read"}, "GET", "/api/v1/apps/web/envs/prod/secrets/reveal", 403},
		{"write key cannot reveal secrets", []string{"write", "deploy", "read"}, "GET", "/api/v1/apps/web/envs/prod/secrets/reveal", 403},
		{"read key cannot exec", []string{"read"}, "GET", "/api/v1/apps/web/exec", 403},
		{"read key cannot create projects", []string{"read"}, "POST", "/api/v1/projects", 403},
		{"deploy key cannot delete projects", []string{"deploy", "read"}, "DELETE", "/api/v1/projects/shop", 403},
		{"write key cannot change platform settings", []string{"write"}, "PUT", "/api/v1/settings/rbac", 403},

		// Credential management is closed to keys, admin included.
		{"admin key cannot change password", []string{"admin"}, "PUT", "/api/v1/users/me/password", 403},
		{"admin key cannot enroll 2FA", []string{"admin"}, "POST", "/api/v1/auth/mfa/totp/enroll", 403},

		{"admin key cannot use cluster access", []string{"admin"}, "GET", "/api/v1/cluster/objects", 403},

		// What keys are meant to do still works.
		{"read key reads", []string{"read"}, "GET", "/api/v1/apps/web", 200},
		{"read key reads its profile", []string{"read"}, "GET", "/api/v1/users/me", 200},
		{"deploy key deploys", []string{"deploy"}, "POST", "/api/v1/apps/web/deploy", 200},
		{"write key deploys", []string{"write"}, "POST", "/api/v1/apps/web/deploy", 200},
		{"write key edits apps", []string{"write"}, "PUT", "/api/v1/apps/web", 200},
		{"write key creates projects", []string{"write"}, "POST", "/api/v1/projects", 200},
		{"admin key reveals secrets", []string{"admin"}, "GET", "/api/v1/apps/web/envs/prod/secrets/reveal", 200},
		{"admin key mints keys", []string{"admin"}, "POST", "/api/v1/auth/tokens", 200},
		{"admin key edits apps", []string{"admin"}, "PUT", "/api/v1/apps/web", 200},

		// Scopes the method default does not grant.
		{"deploy key cannot edit apps", []string{"deploy"}, "PUT", "/api/v1/apps/web", 403},
		{"read key cannot deploy", []string{"read"}, "POST", "/api/v1/apps/web/deploy", 403},
		{"key without scopes is refused", nil, "GET", "/api/v1/apps/web", 403},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			scopeRouter("apikey", tc.scopes).ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.want {
				t.Errorf("%s %s with %v: got %d, want %d (%s)", tc.method, tc.path, tc.scopes, w.Code, tc.want, w.Body.String())
			}
		})
	}
}

// Session users carry no scopes; the check must not apply to them.
func TestRequireAPIKeyScopeIgnoresSessions(t *testing.T) {
	for _, path := range []string{"/api/v1/auth/tokens", "/api/v1/users/me/password"} {
		method := "POST"
		if path == "/api/v1/users/me/password" {
			method = "PUT"
		}
		w := httptest.NewRecorder()
		scopeRouter("jwt", nil).ServeHTTP(w, httptest.NewRequest(method, path, nil))
		if w.Code != http.StatusOK {
			t.Errorf("session %s %s: got %d, want 200", method, path, w.Code)
		}
	}
}

func TestAPIKeyRouteSpecsAreFullPatterns(t *testing.T) {
	for _, spec := range APIKeyRouteSpecs() {
		if spec.Method == "" || len(spec.Pattern) < 8 || spec.Pattern[:8] != "/api/v1/" {
			t.Errorf("route %q %q must have a method and a full gin pattern", spec.Method, spec.Pattern)
		}
	}
}
