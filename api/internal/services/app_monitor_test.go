package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/k8s"
)

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func testDeploy(image, revision string, replicas, available int32) *appsv1.Deployment {
	labels := map[string]string{appLabel: "api", projectLabel: "shop"}
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "shop-prod", UID: "u1", Labels: labels, Generation: 2,
			Annotations: map[string]string{"deployment.kubernetes.io/revision": revision}},
		Spec: appsv1.DeploymentSpec{Replicas: &replicas, Template: corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: image}}}}},
		Status: appsv1.DeploymentStatus{ObservedGeneration: 2, Replicas: replicas, UpdatedReplicas: replicas,
			AvailableReplicas: available, ReadyReplicas: available},
	}
}

func testPod(name, image string, age time.Duration, waiting string, restarts int32) *corev1.Pod {
	cs := corev1.ContainerStatus{Name: "app", RestartCount: restarts}
	if waiting != "" {
		cs.State.Waiting = &corev1.ContainerStateWaiting{Reason: waiting, Message: "why it waits"}
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop-prod", CreationTimestamp: metav1.NewTime(t0.Add(-age)),
			Labels: map[string]string{appLabel: "api"}},
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: image}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{cs}},
	}
}

func TestJudgeRollout(t *testing.T) {
	const img = "acme/api:2"
	withCondition := func(typ appsv1.DeploymentConditionType, status corev1.ConditionStatus, reason string, age time.Duration) *appsv1.Deployment {
		d, at := testDeploy(img, "2", 2, 1), metav1.NewTime(t0.Add(-age))
		d.Status.Conditions = []appsv1.DeploymentCondition{{Type: typ, Status: status, Reason: reason, Message: "exceeded quota", LastUpdateTime: at, LastTransitionTime: at}}
		return d
	}
	stale := testDeploy(img, "2", 1, 1)
	stale.Generation = 3

	for name, tc := range map[string]struct {
		d    *appsv1.Deployment
		pod  *corev1.Pod
		want string
		says string
	}{
		"available":                    {d: testDeploy(img, "2", 1, 1), want: rolloutOK},
		"stopped":                      {d: testDeploy(img, "2", 0, 0)},
		"status from the last version": {d: stale},
		"image missing":                {testDeploy(img, "2", 1, 0), testPod("p", img, 2*time.Minute, "ImagePullBackOff", 0), rolloutFailed, "ImagePullBackOff: why it waits"},
		"image missing, only just":     {d: testDeploy(img, "2", 1, 0), pod: testPod("p", img, 20*time.Second, "ImagePullBackOff", 0)},
		"broken since long ago":        {d: testDeploy(img, "2", 1, 0), pod: testPod("p", img, 5*time.Hour, "ImagePullBackOff", 0)},
		"crash looping":                {testDeploy(img, "2", 1, 0), testPod("p", img, 2*time.Minute, "CrashLoopBackOff", 4), rolloutFailed, "4 restarts"},
		"restarted once":               {d: testDeploy(img, "2", 1, 0), pod: testPod("p", img, 2*time.Minute, "CrashLoopBackOff", 1)},
		"previous version is broken":   {d: testDeploy(img, "2", 1, 0), pod: testPod("p", "acme/api:1", 2*time.Minute, "ImagePullBackOff", 0)},
		"never ready":                  {testDeploy(img, "2", 1, 0), testPod("p", img, 11*time.Minute, "", 0), rolloutFailed, "not ready after 10 minutes"},
		"still starting":               {d: testDeploy(img, "2", 1, 0), pod: testPod("p", img, 5*time.Minute, "", 0)},
		"out of quota":                 {d: withCondition(appsv1.DeploymentReplicaFailure, corev1.ConditionTrue, "FailedCreate", 2*time.Minute), want: rolloutFailed, says: "exceeded quota"},
		"timed out":                    {d: withCondition(appsv1.DeploymentProgressing, corev1.ConditionFalse, "ProgressDeadlineExceeded", time.Minute), want: rolloutFailed, says: "in time"},
		"timed out before the upgrade": {d: withCondition(appsv1.DeploymentProgressing, corev1.ConditionFalse, "ProgressDeadlineExceeded", 3*time.Hour)},
	} {
		var pods []corev1.Pod
		if tc.pod != nil {
			pods = append(pods, *tc.pod)
		}
		got, reason := judgeRollout(tc.d, pods, t0)
		if got != tc.want || !strings.Contains(reason, tc.says) {
			t.Errorf("%s: got %q (%s), want %q", name, got, reason, tc.want)
		}
	}
}

func TestAlertFiresOnceAfterItsDurationAndResolves(t *testing.T) {
	rule := db.AlertRule{Name: "Hot", Metric: "cpu", Operator: ">", Threshold: 80, DurationSeconds: 60}
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	var s db.AlertState
	for _, step := range []struct {
		at   int
		r    reading
		want EventType
	}{
		{0, reading{Value: 90}, ""},
		{30, reading{Value: 50}, ""}, // a dip restarts the wait
		{60, reading{Value: 90}, ""},
		{90, reading{Problem: "gone"}, ""}, // and so does not knowing
		{120, reading{Value: 90}, ""},
		{150, reading{Value: 90}, ""},
		{180, reading{Value: 91}, EventAlertFired},
		{210, reading{Value: 95}, ""},
		{240, reading{Problem: "gone"}, ""}, // unknown is not recovered
		{270, reading{Value: 10}, EventAlertResolved},
		{300, reading{Value: 10}, ""},
	} {
		var got EventType
		if s, got = stepAlert(rule, s, step.r, at(step.at)); got != step.want {
			t.Errorf("at %ds: %q, want %q", step.at, got, step.want)
		}
	}
}

func TestUtilizationNeedsRealFigures(t *testing.T) {
	pod := *testPod("p", "i", time.Hour, "", 0)
	usage := map[string]k8s.PodMetricsUsage{"p": {CPU: "150m", Memory: "64Mi"}}
	if r := utilization("cpu", []corev1.Pod{pod}, usage); r.Problem == "" {
		t.Error("no request or limit must be a problem, not 0%")
	}
	pod.Spec.Containers[0].Resources.Requests = corev1.ResourceList{"cpu": resource.MustParse("100m"), "memory": resource.MustParse("64Mi")}
	if r := utilization("cpu", []corev1.Pod{pod}, usage); r.Value < 149 || r.Value > 151 {
		t.Errorf("of the request: %+v", r)
	}
	pod.Spec.Containers[0].Resources.Limits = corev1.ResourceList{"cpu": resource.MustParse("200m"), "memory": resource.MustParse("128Mi")}
	if r := utilization("cpu", []corev1.Pod{pod}, usage); r.Value < 74 || r.Value > 76 {
		t.Errorf("of the limit: %+v", r)
	}
	if r := utilization("memory", []corev1.Pod{pod}, usage); r.Value < 49 || r.Value > 51 {
		t.Errorf("memory: %+v", r)
	}
	if r := utilization("cpu", []corev1.Pod{pod}, nil); r.Problem == "" {
		t.Error("unmeasured pods must be a problem, not 0%")
	}
}

// memMonitorStore keeps what Postgres would.
type memMonitorStore struct {
	rules    []db.AlertRule
	states   map[string]db.AlertState
	rollouts map[string]db.Rollout
	health   map[string]db.HealthState
	now      func() time.Time
	marked   int
}

func (m *memMonitorStore) ListEnabledAlertRules(context.Context) ([]db.AlertRule, error) {
	return m.rules, nil
}
func (m *memMonitorStore) ListAlertStates(context.Context) ([]db.AlertState, error) {
	var out []db.AlertState
	for _, s := range m.states {
		out = append(out, s)
	}
	return out, nil
}
func (m *memMonitorStore) SaveAlertState(_ context.Context, s db.AlertState) error {
	m.states[s.Key()] = s
	return nil
}
func (m *memMonitorStore) DeleteAlertState(_ context.Context, s db.AlertState) error {
	delete(m.states, s.Key())
	return nil
}
func (m *memMonitorStore) MarkAlertTriggered(context.Context, string) error { m.marked++; return nil }
func (m *memMonitorStore) RolloutOutcomes(context.Context) (map[string]db.Rollout, error) {
	return m.rollouts, nil
}
func (m *memMonitorStore) RecordRollout(_ context.Context, ns, app, rev, outcome string) (bool, error) {
	m.rollouts[ns+"/"+app] = db.Rollout{Revision: rev, Outcome: outcome, DecidedAt: m.now()}
	return true, nil
}
func (m *memMonitorStore) ListHealthStates(context.Context) ([]db.HealthState, error) {
	var out []db.HealthState
	for _, s := range m.health {
		out = append(out, s)
	}
	return out, nil
}
func (m *memMonitorStore) SaveHealthState(_ context.Context, s db.HealthState) error {
	m.health[s.Namespace+"/"+s.AppID] = s
	return nil
}
func (m *memMonitorStore) DeleteHealthState(_ context.Context, s db.HealthState) error {
	delete(m.health, s.Namespace+"/"+s.AppID)
	return nil
}

type sentEvents []NotificationEvent

func (s *sentEvents) Send(_ context.Context, e NotificationEvent) { *s = append(*s, e) }

func (s *sentEvents) take() string {
	var out []string
	for _, e := range *s {
		out = append(out, string(e.Type)+" "+e.ProjectID+"/"+e.Environment+"/"+e.AppID)
	}
	*s = nil
	return strings.Join(out, ", ")
}

func TestMonitorAnnouncesEachThingOnce(t *testing.T) {
	ctx, now := context.Background(), t0
	cs := fake.NewSimpleClientset(testDeploy("acme/api:1", "1", 1, 1), testPod("old", "acme/api:1", time.Hour, "", 0))
	store := &memMonitorStore{states: map[string]db.AlertState{}, rollouts: map[string]db.Rollout{}, health: map[string]db.HealthState{}, now: func() time.Time { return now },
		rules: []db.AlertRule{
			{ID: "r1", ProjectID: "shop", Name: "Down", Metric: "replicas", Operator: "<", Threshold: 1, DurationSeconds: 60},
			{ID: "r2", ProjectID: "other", Name: "Not ours", Metric: "replicas", Operator: "<", Threshold: 9, DurationSeconds: 1},
		}}
	var sent sentEvents
	m := &AppMonitor{store: store, k8s: &k8s.Client{Clientset: cs}, notify: &sent, now: func() time.Time { return now },
		lock: func(context.Context) (bool, func(), error) { return true, func() {}, nil }}
	pass := func(want string) {
		t.Helper()
		if err := m.check(ctx); err != nil {
			t.Fatal(err)
		}
		if got := sent.take(); got != want {
			t.Errorf("sent %q, want %q", got, want)
		}
		now = now.Add(monitorInterval)
	}
	apply := func(d *appsv1.Deployment) {
		t.Helper()
		if _, err := cs.AppsV1().Deployments("shop-prod").Update(ctx, d, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	pass("") // healthy, and now known to have deployed well
	// It breaks later. That is an alert, not a failed deploy.
	broken := testPod("broke", "acme/api:1", 2*time.Minute, "CrashLoopBackOff", 9)
	_, _ = cs.CoreV1().Pods("shop-prod").Create(ctx, broken, metav1.CreateOptions{})
	apply(testDeploy("acme/api:1", "1", 1, 0))
	pass("")
	pass("")
	pass("alert.fired shop/prod/api")
	pass("")

	// A new version whose image does not exist.
	_, _ = cs.CoreV1().Pods("shop-prod").Create(ctx, testPod("new", "acme/api:2", 90*time.Second, "ImagePullBackOff", 0), metav1.CreateOptions{})
	apply(testDeploy("acme/api:2", "2", 1, 0))
	pass("deploy.failed shop/prod/api")
	pass("")

	apply(testDeploy("acme/api:3", "3", 1, 1))
	pass("alert.resolved shop/prod/api")
	if store.marked != 1 || len(store.states) != 0 {
		t.Errorf("marked %d times, states left %v", store.marked, store.states)
	}

	// Stopping an app on purpose is not an outage.
	apply(testDeploy("acme/api:3", "3", 0, 0))
	pass("")
	pass("")
	pass("")
	pass("")
}

func TestErrorRateReadsPrometheus(t *testing.T) {
	answer := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query().Get("query"); !strings.Contains(q, `shop-prod-api-[^-]+@kubernetes`) {
			t.Errorf("query %s", q)
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[` + answer + `]}}`))
	}))
	defer srv.Close()
	url := srv.URL
	m := &AppMonitor{k8s: &k8s.Client{}, now: time.Now, prometheus: func(context.Context) string { return url }}
	w := workload{deploy: testDeploy("i", "1", 1, 1)}

	if r := m.errorRate(context.Background(), w); r.Problem == "" {
		t.Error("no series must be a problem, not 0%")
	}
	for value, want := range map[string]float64{"12.5": 12.5, "NaN": 0} {
		answer = `{"metric":{},"values":[[1,"99"],[2,"` + value + `"]]}`
		if r := m.errorRate(context.Background(), w); r.Problem != "" || r.Value != want {
			t.Errorf("%s: %+v", value, r)
		}
	}
	url = ""
	if r := m.errorRate(context.Background(), w); !strings.Contains(r.Problem, "Prometheus") {
		t.Errorf("without Prometheus: %+v", r)
	}
}
