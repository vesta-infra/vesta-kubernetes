package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kubernetes.getvesta.sh/api/internal/k8s"
)

// releasedApp is decoded the way the Kubernetes client decodes a response, so its
// numbers have the types the handler meets in a real cluster.
func releasedApp(t *testing.T) *unstructured.Unstructured {
	t.Helper()
	app := &unstructured.Unstructured{}
	err := app.UnmarshalJSON([]byte(`{
		"apiVersion": "kubernetes.getvesta.sh/v1alpha1", "kind": "VestaApp",
		"metadata": {"name": "web", "namespace": "vesta-system"},
		"spec": {"project": "shop", "image": {"repository": "registry:5000/web", "tag": "base"},
			"environments": [{"name": "dev", "image": {"tag": "bad"}}, {"name": "prod", "image": {"tag": "p1"}}]},
		"status": {"deploymentHistory": [
			{"version": 1, "image": "registry:5000/web:good", "environment": "dev"},
			{"version": 2, "image": "registry:5000/web:p1", "environment": "prod"},
			{"version": 3, "image": "registry:5000/web:bad", "environment": "dev"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func rollback(h *Handler, body string) *httptest.ResponseRecorder {
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "developer"); c.Set("userId", "u") })
	r.POST("/apps/:appId/rollback", h.RollbackApp)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/apps/web/rollback", strings.NewReader(body)))
	return w
}

func envTags(t *testing.T, h *Handler) string {
	t.Helper()
	var tags []string
	for _, e := range at(t, getObj(t, h, k8s.VestaAppGVR, "web"), "spec", "environments").([]interface{}) {
		tags = append(tags, at(t, e.(map[string]interface{}), "image", "tag").(string))
	}
	return strings.Join(tags, ",")
}

func TestRollbackReturnsOnlyThatEnvironmentToTheVersion(t *testing.T) {
	h := newEnvHandler(t, releasedApp(t))
	if w := rollback(h, `{"environment":"dev","version":1}`); w.Code != 202 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := envTags(t, h); got != "good,p1" {
		t.Errorf("dev,prod tags = %s", got)
	}
	if got := at(t, getObj(t, h, k8s.VestaAppGVR, "web"), "spec", "image", "tag"); got != "base" {
		t.Errorf("default tag changed to %v", got)
	}
}

func TestRollbackRefusesOtherVersions(t *testing.T) {
	for body, want := range map[string]string{
		`{"environment":"dev","version":2}`: `belongs to environment`,
		`{"environment":"dev","version":9}`: `not found in history`,
	} {
		h := newEnvHandler(t, releasedApp(t))
		if w := rollback(h, body); w.Code != 400 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
		if got := envTags(t, h); got != "bad,p1" {
			t.Errorf("%s changed the tags to %s", body, got)
		}
	}
}

func TestRollbackRetriesWhenTheOperatorWritesFirst(t *testing.T) {
	h := newEnvHandler(t, releasedApp(t))
	conflicts := 0
	h.K8s.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("update", "*",
		func(k8stesting.Action) (bool, runtime.Object, error) {
			if conflicts++; conflicts > 1 {
				return false, nil, nil
			}
			return true, nil, k8serrors.NewConflict(schema.GroupResource{Resource: "vestaapps"}, "web", nil)
		})
	if w := rollback(h, `{"environment":"dev","version":1}`); w.Code != 202 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := envTags(t, h); got != "good,p1" {
		t.Errorf("dev,prod tags = %s", got)
	}
}
