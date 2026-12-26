package handlers

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"kubernetes.getvesta.sh/api/internal/k8s"
)

func TestWakingKeepsScaleToZeroSettings(t *testing.T) {
	h := newEnvHandler(t, resource("VestaApp", "web", obj{}, obj{"project": "shop",
		"sleep": obj{"enabled": true, "autoSleep": true, "wakeOnTraffic": true, "inactivityTimeout": "10m"}}))
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Set("userId", "u") })
	r.POST("/apps/:appId/sleep", h.SleepApp)
	r.POST("/apps/:appId/wake", h.WakeApp)
	for path, want := range map[string]string{"sleep": "sleeping", "wake": "running"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/apps/web/"+path, nil))
		app := getObj(t, h, k8s.VestaAppGVR, "web")
		if w.Code != 200 || at(t, app, "spec", "desiredState") != want {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		for key, value := range map[string]interface{}{"enabled": true, "autoSleep": true, "wakeOnTraffic": true, "inactivityTimeout": "10m"} {
			if got := at(t, app, "spec", "sleep", key); got != value {
				t.Errorf("after %s, %s = %v", path, key, got)
			}
		}
	}
}
