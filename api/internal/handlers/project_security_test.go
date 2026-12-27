package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"kubernetes.getvesta.sh/api/internal/k8s"
)

func TestProjectSecurityLevel(t *testing.T) {
	for _, tc := range []struct {
		name, role, before, body string
		code                     int
		after                    interface{}
	}{
		{"admin sets it", "admin", "", `{"securityProfile":"legacy"}`, 200, "legacy"},
		{"admin clears it", "admin", "legacy", `{"securityProfile":null}`, 200, nil},
		{"empty clears it too", "admin", "legacy", `{"securityProfile":""}`, 200, nil},
		{"no such level", "admin", "legacy", `{"securityProfile":"none"}`, 400, "legacy"},
		{"not a name", "admin", "legacy", `{"securityProfile":{"a":1}}`, 400, "legacy"},
		{"developer cannot lower it", "developer", "restricted", `{"securityProfile":"legacy"}`, 403, "restricted"},
		{"nor clear it", "developer", "restricted", `{"securityProfile":null}`, 403, "restricted"},
		{"viewer cannot", "viewer", "", `{"securityProfile":"legacy"}`, 403, nil},
		{"developer still edits the rest", "developer", "restricted", `{"displayName":"Shop"}`, 200, "restricted"},
		{"and may send it unchanged", "developer", "restricted", `{"displayName":"Shop","securityProfile":"restricted"}`, 200, "restricted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := obj{"environments": []interface{}{obj{"name": "dev"}}}
			if tc.before != "" {
				spec["securityProfile"] = tc.before
			}
			h := newEnvHandler(t, resource("VestaProject", "shop", obj{}, spec))
			r := gin.New()
			r.Use(func(c *gin.Context) { c.Set("role", tc.role); c.Set("userId", "u") })
			r.PUT("/projects/:projectId", h.UpdateProject)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("PUT", "/projects/shop", strings.NewReader(tc.body)))
			got := at(t, getObj(t, h, k8s.VestaProjectGVR, "shop"), "spec")
			if level := got.(map[string]interface{})["securityProfile"]; w.Code != tc.code || level != tc.after {
				t.Errorf("%d %v, want %d %v: %s", w.Code, level, tc.code, tc.after, w.Body)
			}
		})
	}
}
