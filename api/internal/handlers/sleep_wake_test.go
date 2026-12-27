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

func TestWakingAnAppSetToNoReplicas(t *testing.T) {
	env := func(name string, extra obj) obj {
		extra["name"] = name
		return extra
	}
	zero, one := int64(0), int64(1)
	for name, tc := range map[string]struct {
		envs []interface{}
		want []interface{}
	}{
		"all at zero":      {[]interface{}{env("dev", obj{"replicas": zero}), env("prod", obj{"replicas": zero})}, []interface{}{one, one}},
		"one kept at zero": {[]interface{}{env("dev", obj{"replicas": zero}), env("prod", obj{"replicas": int64(3)})}, []interface{}{zero, int64(3)}},
		"unset means one":  {[]interface{}{env("dev", obj{"replicas": zero}), env("prod", obj{})}, []interface{}{zero, nil}},
		"autoscaled is up": {[]interface{}{env("dev", obj{"replicas": zero, "autoscale": obj{"enabled": true}})}, []interface{}{zero}},
	} {
		h := newEnvHandler(t, resource("VestaApp", "web", obj{}, obj{"project": "shop", "desiredState": "sleeping", "environments": tc.envs}))
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Set("role", "admin"); c.Set("userId", "u") })
		r.POST("/apps/:appId/wake", h.WakeApp)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/apps/web/wake", nil))
		app := getObj(t, h, k8s.VestaAppGVR, "web")
		if w.Code != 200 || at(t, app, "spec", "desiredState") != "running" {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		got, _, _ := unstructuredNestedSlice(app, "spec", "environments")
		for i, want := range tc.want {
			if replicas := got[i].(map[string]interface{})["replicas"]; replicas != want {
				t.Errorf("%s: environment %d has %v replicas, want %v", name, i, replicas, want)
			}
		}
	}
}
