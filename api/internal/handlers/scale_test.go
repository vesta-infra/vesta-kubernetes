package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

	"kubernetes.getvesta.sh/api/internal/k8s"
)

func scalableApp(t *testing.T, spec string) *unstructured.Unstructured {
	t.Helper()
	app := &unstructured.Unstructured{}
	if err := app.UnmarshalJSON([]byte(`{"apiVersion": "kubernetes.getvesta.sh/v1alpha1", "kind": "VestaApp",
		"metadata": {"name": "web", "namespace": "vesta-system"}, "spec": ` + spec + `}`)); err != nil {
		t.Fatal(err)
	}
	return app
}

func scale(h *Handler, body string) *httptest.ResponseRecorder {
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "developer"); c.Set("userId", "u") })
	r.POST("/apps/:appId/scale", h.ScaleApp)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/apps/web/scale", strings.NewReader(body)))
	return w
}

const twoEnvs = `{"project": "shop", "environments": [
	{"name": "dev", "replicas": 2, "image": {"tag": "d1"}},
	{"name": "prod", "replicas": 3, "image": {"tag": "p1"}},
	{"name": "auto", "autoscale": {"enabled": true, "maxReplicas": 5}}]}`

// The request used to answer 200 while writing a field that does not exist.
func TestScaleChangesOnlyTheNamedEnvironment(t *testing.T) {
	for body, want := range map[string]int64{
		`{"environment":"dev","replicas":4}`: 4,
		`{"environment":"dev","replicas":0}`: 0,
	} {
		h := newEnvHandler(t, scalableApp(t, twoEnvs))
		conflicts := 0
		h.K8s.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("update", "*",
			func(k8stesting.Action) (bool, runtime.Object, error) {
				if conflicts++; conflicts > 1 {
					return false, nil, nil
				}
				return true, nil, k8serrors.NewConflict(schema.GroupResource{Resource: "vestaapps"}, "web", nil)
			})
		if w := scale(h, body); w.Code != 200 {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
		envs := at(t, getObj(t, h, k8s.VestaAppGVR, "web"), "spec", "environments").([]interface{})
		dev, prod := envs[0].(map[string]interface{}), envs[1].(map[string]interface{})
		if dev["replicas"] != want || prod["replicas"] != int64(3) {
			t.Errorf("%s: dev=%v prod=%v", body, dev["replicas"], prod["replicas"])
		}
		if at(t, dev, "image", "tag") != "d1" {
			t.Error("scaling lost the deployed tag")
		}
	}
}

func TestScaleRefusesWhatItCannotDo(t *testing.T) {
	for body, want := range map[string]struct {
		code int
		text string
	}{
		`{"replicas":2}`:                      {400, "dev, prod, auto"},
		`{"environment":"nope","replicas":2}`: {400, "no environment"},
		`{"environment":"auto","replicas":2}`: {409, "autoscaled"},
		`{"environment":"dev","replicas":-1}`: {400, "min"},
		`{"environment":"dev"}`:               {400, "required"},
	} {
		h := newEnvHandler(t, scalableApp(t, twoEnvs))
		if w := scale(h, body); w.Code != want.code || !strings.Contains(w.Body.String(), want.text) {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	if w := scale(newEnvHandler(t), `{"environment":"dev","replicas":1}`); w.Code != 404 {
		t.Errorf("missing app: %d %s", w.Code, w.Body)
	}
}

func TestScaleWithOneEnvironmentNeedsNoName(t *testing.T) {
	h := newEnvHandler(t, scalableApp(t, `{"project": "shop", "desiredState": "stopped", "environments": [{"name": "dev"}]}`))
	w := scale(h, `{"replicas":2}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "app is stopped") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	envs := at(t, getObj(t, h, k8s.VestaAppGVR, "web"), "spec", "environments").([]interface{})
	if got := envs[0].(map[string]interface{})["replicas"]; got != int64(2) {
		t.Errorf("replicas = %v", got)
	}
}
