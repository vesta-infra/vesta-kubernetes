package handlers

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/middleware"
	"kubernetes.getvesta.sh/api/internal/models"
)

// rolledOut is what the cluster holds for "web" in shop/dev: a Deployment on a tag and one
// pod of it.
func rolledOut(tag string, change func(*appsv1.Deployment, *corev1.Pod)) *k8sfake.Clientset {
	one := int32(1)
	labels := map[string]string{"kubernetes.getvesta.sh/app": "web", "kubernetes.getvesta.sh/project": "shop"}
	started := metav1.NewTime(time.Now().Add(-2 * time.Minute))
	spec := corev1.PodSpec{Containers: []corev1.Container{{Name: "web", Image: "registry:5000/web:" + tag}}}
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop-dev", Generation: 2, Labels: labels},
		Spec:       appsv1.DeploymentSpec{Replicas: &one, Template: corev1.PodTemplateSpec{Spec: spec}},
		Status:     appsv1.DeploymentStatus{ObservedGeneration: 2, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1},
	}
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "web-1", Namespace: "shop-dev", Labels: labels, CreationTimestamp: started},
		Spec:       spec,
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: started}}},
	}
	if change != nil {
		change(d, p)
	}
	return k8sfake.NewSimpleClientset(d, p)
}

func deployRoutes(h *Handler, scopes ...string) func(method, path, body string) *httptest.ResponseRecorder {
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("role", "developer")
		c.Set("userId", "u")
		c.Set("authType", "apikey")
		c.Set("tokenScopes", scopes)
	})
	r.Use(middleware.RequireAPIKeyScope())
	r.POST("/api/v1/apps/:appId/deploy", middleware.RequireScope("deploy", "write"), h.DeployApp)
	r.POST("/api/v1/apps/:appId/rollback", middleware.RequireScope("deploy", "write"), h.RollbackApp)
	r.GET("/api/v1/apps/:appId/deployments/:deployId", middleware.RequireScope("deploy", "write", "read"), h.GetDeployStatus)
	return func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
}

func TestADeployCanBeFollowedToItsEnd(t *testing.T) {
	h := newEnvHandler(t, releasedApp(t))
	h.K8s.Clientset = rolledOut("bad", nil) // the previous version, healthy
	send := deployRoutes(h, "deploy")

	w := send("POST", "/api/v1/apps/web/deploy", `{"environment":"dev","tag":"v2"}`)
	expect(t, w, 202, "")
	var made models.DeployResponse
	if err := json.Unmarshal(w.Body.Bytes(), &made); err != nil {
		t.Fatal(err)
	}
	// Scripts already read these.
	if !strings.HasPrefix(made.ID, "deploy-web-dev-") || made.AppID != "web" || made.Status != "deploying" ||
		made.Image != "registry:5000/web:v2" || made.TriggeredBy != "user:u" || made.TriggeredAt == "" {
		t.Errorf("deploy answered %+v", made)
	}
	follow := func(status, reason string) {
		t.Helper()
		w := send("GET", made.StatusURL, "")
		var got models.DeployStatusResponse
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		if w.Code != 200 || got.Status != status || !strings.Contains(got.Reason, reason) || got.ID != made.ID {
			t.Errorf("got %d %s, want %s %q", w.Code, w.Body, status, reason)
		}
	}

	follow("deploying", "") // a healthy previous version is not this deploy

	h.K8s.Clientset = rolledOut("v2", func(d *appsv1.Deployment, p *corev1.Pod) { d.Status.ObservedGeneration = 1 })
	follow("deploying", "")

	h.K8s.Clientset = rolledOut("v2", func(d *appsv1.Deployment, p *corev1.Pod) {
		d.Status.AvailableReplicas = 0
		p.Status = corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{
			{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "not found"}}}}}
	})
	follow("failed", "ImagePullBackOff: not found")

	h.K8s.Clientset = rolledOut("v2", nil)
	follow("running", "")

	expect(t, send("POST", "/api/v1/apps/web/deploy", `{"environment":"dev","tag":"v3"}`), 202, "")
	follow("superseded", "v3")
}

func TestAPodJustStartedWithoutAHealthCheckIsNotYetRunning(t *testing.T) {
	for name, tc := range map[string]struct {
		probe *corev1.Probe
		want  string
	}{"no check": {nil, "deploying"}, "with a check": {&corev1.Probe{}, "running"}} {
		h := newEnvHandler(t, releasedApp(t))
		h.K8s.Clientset = rolledOut("bad", func(d *appsv1.Deployment, p *corev1.Pod) {
			p.Spec.Containers[0].ReadinessProbe = tc.probe
			p.Status.Conditions[0].LastTransitionTime = metav1.Now()
		})
		w := deployRoutes(h, "deploy")("GET", "/api/v1/apps/web/deployments/x?environment=dev&tag=bad", "")
		if !strings.Contains(w.Body.String(), `"status":"`+tc.want+`"`) {
			t.Errorf("%s: %s, want %s", name, w.Body, tc.want)
		}
	}
}

func TestDeployStatusOfAnAppThatIsDown(t *testing.T) {
	for state, reason := range map[string]string{"sleeping": "asleep", "stopped": "stopped"} {
		app := releasedApp(t)
		_ = unstructured.SetNestedField(app.Object, state, "spec", "desiredState")
		h := newEnvHandler(t, app)
		h.K8s.Clientset = rolledOut("bad", nil)
		w := deployRoutes(h, "deploy")("GET", "/api/v1/apps/web/deployments/x?environment=dev&tag=bad", "")
		expect(t, w, 200, `"status":"stopped","reason":"the app is `+reason)
	}
}

func TestDeployStatusWithoutATagIsAboutWhatIsThere(t *testing.T) {
	h := newEnvHandler(t, releasedApp(t))
	h.K8s.Clientset = rolledOut("anything", nil)
	expect(t, deployRoutes(h, "read")("GET", "/api/v1/apps/web/deployments/x?environment=dev", ""), 200, `"status":"running"`)
}

func TestRollbackCanBeFollowed(t *testing.T) {
	h := newEnvHandler(t, releasedApp(t))
	h.K8s.Clientset = rolledOut("bad", nil)
	send := deployRoutes(h, "deploy")
	var made models.DeployResponse
	_ = json.Unmarshal(send("POST", "/api/v1/apps/web/rollback", `{"environment":"dev","version":1}`).Body.Bytes(), &made)
	expect(t, send("GET", made.StatusURL, ""), 200, `"status":"deploying"`)
	h.K8s.Clientset = rolledOut("good", nil)
	expect(t, send("GET", made.StatusURL, ""), 200, `"status":"running"`)
}

func TestDeployStatusRefusals(t *testing.T) {
	h := newEnvHandler(t, releasedApp(t))
	h.K8s.Clientset = k8sfake.NewSimpleClientset()
	send := deployRoutes(h, "deploy")
	expect(t, send("GET", "/api/v1/apps/web/deployments/x", ""), 400, "environment is required")
	expect(t, send("GET", "/api/v1/apps/web/deployments/x?environment=qa", ""), 400, "not found on app")
	expect(t, send("GET", "/api/v1/apps/none/deployments/x?environment=dev", ""), 404, "app not found")
	expect(t, send("GET", "/api/v1/apps/web/deployments/x?environment=prod&tag=p1", ""), 200, `"deploying"`)
	expect(t, deployRoutes(h, "nothing")("GET", "/api/v1/apps/web/deployments/x?environment=dev", ""), 403, "scope")
}
