package middleware

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// API key scopes, enforced for every authenticated route.
//
// Before this, scopes were checked only where a route carried RequireScope, which was the
// per-app routes. Everything else accepted any API key, so a "read" key could mint itself
// an "admin" key at POST /auth/tokens, reveal secret values, open a shell in a pod, or
// delete a project. Here the decision is made once, for the whole group, and a route that
// is not named below gets a default from its method: an endpoint added later is covered
// without anyone having to remember.
//
// Session (JWT) users are unaffected; scopes are a property of API keys only.
//
// RequireScope on individual routes still runs after this and must also pass. Where the
// two agree it is redundant; it is kept so the route list in main.go keeps showing intent.

// apiKeyForbiddenPrefixes are routes an API key may never reach, whatever its scopes:
// managing the account's own credentials, and cluster access. A leaked key must not be able to turn itself
// into the account by changing the password or the second factor.
var apiKeyForbiddenPrefixes = []string{
	"/api/v1/auth/mfa/",
	"/api/v1/auth/reauth/",
	// Cluster access is cluster-admin. It is for a person who has just proved who they are,
	// which a key cannot do.
	"/api/v1/cluster/",
}

var apiKeyForbiddenRoutes = map[route]bool{
	{"PUT", "/api/v1/users/me"}:          true,
	{"PUT", "/api/v1/users/me/password"}: true,
}

// apiKeyAdminPrefixes need the admin scope for every method: platform administration,
// and managing API keys themselves.
var apiKeyAdminPrefixes = []string{
	"/api/v1/auth/tokens",
	"/api/v1/settings/",
	"/api/v1/system/update",
	"/api/v1/audit-logs",
	"/api/v1/webhook-deliveries",
	"/api/v1/github/manifest",
}

// apiKeyRouteScopes are routes whose required scope differs from the method default. A
// key passes with any one of the listed scopes; admin always passes.
var apiKeyRouteScopes = map[route][]string{
	// Secret values, shells and pod filesystems: one capability by several routes, the
	// same grouping rbac.ActionSecrets uses.
	{"GET", "/api/v1/apps/:appId/envs/:env/secrets/reveal"}:            {"admin"},
	{"GET", "/api/v1/secrets/:secretId/reveal"}:                        {"admin"},
	{"GET", "/api/v1/projects/:projectId/shared-secrets/:name/reveal"}: {"admin"},
	{"GET", "/api/v1/projects/:projectId/addons/:name/credentials"}:    {"admin"},
	{"GET", "/api/v1/apps/:appId/exec"}:                                {"admin"},
	{"GET", "/api/v1/projects/:projectId/addons/:name/exec"}:           {"admin"},
	{"GET", "/api/v1/apps/:appId/files"}:                               {"admin"},
	{"GET", "/api/v1/apps/:appId/files/read"}:                          {"admin"},
	{"POST", "/api/v1/apps/:appId/files/write"}:                        {"admin"},
	// An export bundle carries the project's secrets.
	{"POST", "/api/v1/projects/:projectId/export"}: {"admin"},
	{"POST", "/api/v1/projects/import"}:            {"admin"},

	// Global-admin routes outside the admin prefixes.
	{"GET", "/api/v1/users"}:                {"admin"},
	{"POST", "/api/v1/auth/register"}:       {"admin"},
	{"DELETE", "/api/v1/users/:userId/mfa"}: {"admin"},
	{"POST", "/api/v1/teams"}:               {"admin"},
	{"DELETE", "/api/v1/teams/:teamId"}:     {"admin"},

	// Operating an existing app: a deploy key may do these without write.
	{"POST", "/api/v1/apps/:appId/deploy"}:                                        {"deploy", "write"},
	{"POST", "/api/v1/apps/:appId/rollback"}:                                      {"deploy", "write"},
	{"POST", "/api/v1/apps/:appId/restart"}:                                       {"deploy", "write"},
	{"POST", "/api/v1/apps/:appId/scale"}:                                         {"deploy", "write"},
	{"POST", "/api/v1/apps/:appId/sleep"}:                                         {"deploy", "write"},
	{"POST", "/api/v1/apps/:appId/wake"}:                                          {"deploy", "write"},
	{"POST", "/api/v1/apps/:appId/stop"}:                                          {"deploy", "write"},
	{"POST", "/api/v1/apps/:appId/start"}:                                         {"deploy", "write"},
	{"POST", "/api/v1/apps/:appId/cronjobs/:name/trigger"}:                        {"deploy", "write"},
	{"POST", "/api/v1/apps/:appId/builds"}:                                        {"deploy", "write"},
	{"POST", "/api/v1/apps/:appId/builds/:buildId/cancel"}:                        {"deploy", "write"},
	{"POST", "/api/v1/projects/:projectId/scheduled-deployments"}:                 {"deploy", "write"},
	{"DELETE", "/api/v1/projects/:projectId/scheduled-deployments/:deploymentId"}: {"deploy", "write"},
}

// APIKeyRouteSpecs returns every exact route named in the scope table, so startup can
// check each one is registered. A typo there would not fail anything: the route would
// silently fall back to its method default.
func APIKeyRouteSpecs() []RouteSpec {
	out := make([]RouteSpec, 0, len(apiKeyRouteScopes)+len(apiKeyForbiddenRoutes))
	for r := range apiKeyRouteScopes {
		out = append(out, RouteSpec{Method: r.method, Pattern: r.pattern})
	}
	for r := range apiKeyForbiddenRoutes {
		out = append(out, RouteSpec{Method: r.method, Pattern: r.pattern})
	}
	return out
}

// RequiredAPIKeyScopes returns the scopes, any one of which an API key needs to reach a
// route, or nil when no API key may reach it. routePattern must be c.FullPath().
func RequiredAPIKeyScopes(method, routePattern string) []string {
	method = strings.ToUpper(method)
	r := route{method: method, pattern: routePattern}

	if apiKeyForbiddenRoutes[r] {
		return nil
	}
	for _, p := range apiKeyForbiddenPrefixes {
		if strings.HasPrefix(routePattern, p) {
			return nil
		}
	}
	if scopes, ok := apiKeyRouteScopes[r]; ok {
		return scopes
	}
	for _, p := range apiKeyAdminPrefixes {
		if strings.HasPrefix(routePattern, p) {
			return []string{"admin"}
		}
	}
	if method == http.MethodGet || method == http.MethodHead {
		return []string{"read"}
	}
	return []string{"write"}
}

// RequireAPIKeyScope enforces RequiredAPIKeyScopes for API keys. Register it on the
// authenticated group with Use(), after AuthRequired and before any route.
func RequireAPIKeyScope() gin.HandlerFunc {
	return func(c *gin.Context) {
		if authType, _ := c.Get("authType"); authType != "apikey" {
			c.Next()
			return
		}

		required := RequiredAPIKeyScopes(c.Request.Method, c.FullPath())
		if required == nil {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"code":    403,
				"message": "API keys cannot be used here; sign in instead",
			})
			return
		}

		raw, _ := c.Get("tokenScopes")
		have, _ := raw.([]string)
		for _, h := range have {
			if h == "admin" {
				c.Next()
				return
			}
			for _, need := range required {
				if h == need {
					c.Next()
					return
				}
			}
		}

		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
			"code":    403,
			"message": "API key missing required scope: " + strings.Join(required, " or "),
		})
	}
}
