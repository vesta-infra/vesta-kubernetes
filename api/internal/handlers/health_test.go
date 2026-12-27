package handlers

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func healthOf(h *Handler) *httptest.ResponseRecorder {
	r := gin.New()
	r.GET("/health/dashboard", h.GetHealthDashboard)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/health/dashboard", nil))
	return w
}

// The page used to send one request per app, and with enough apps never finished loading.
func TestHealthAsksForPodsOnce(t *testing.T) {
	pod := func(ns, app, name string, ready bool, restarts int32) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: map[string]string{appLabel: app}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Ready: ready, RestartCount: restarts}}}}
	}
	var apps, pods []runtime.Object
	for i := 0; i < 40; i++ {
		name := fmt.Sprintf("app%d", i)
		apps = append(apps, resource("VestaApp", name, obj{}, obj{"project": "shop", "environments": []interface{}{obj{"name": "dev"}}}))
		pods = append(pods, pod("shop-dev", name, name+"-a", true, 1), pod("shop-dev", name, name+"-b", false, 2),
			// The same app name somewhere else is not this app.
			pod("other-dev", name, name+"-c", true, 50))
	}
	h := newEnvHandler(t, apps...)
	clientset := k8sfake.NewSimpleClientset(pods...)
	h.K8s.Clientset = clientset

	w := healthOf(h)
	var got struct {
		Apps []struct{ ReadyPods, TotalPods, Restarts int }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || len(got.Apps) != 40 {
		t.Fatalf("%d %v %s", w.Code, err, w.Body)
	}
	for _, app := range got.Apps {
		if app.ReadyPods != 1 || app.TotalPods != 2 || app.Restarts != 3 {
			t.Fatalf("%+v", app)
		}
	}
	if n := len(clientset.Actions()); n != 1 {
		t.Errorf("%d requests for pods, want 1", n)
	}
}

func TestHealthSaysWhenPodsCannotBeListed(t *testing.T) {
	h := newEnvHandler(t)
	clientset := k8sfake.NewSimpleClientset()
	clientset.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, fmt.Errorf("no answer") })
	h.K8s.Clientset = clientset
	if w := healthOf(h); w.Code != 500 {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
