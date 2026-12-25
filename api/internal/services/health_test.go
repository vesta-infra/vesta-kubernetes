package services

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/k8s"
)

func TestAppHealthSaysWhy(t *testing.T) {
	probed := testPod("p", "i", time.Hour, "", 0)
	probed.Spec.Containers[0].ReadinessProbe = &corev1.Probe{}
	probed.Status.ContainerStatuses[0].State.Running = &corev1.ContainerStateRunning{}
	justCrashed := testPod("p", "i", time.Hour, "", 6)
	justCrashed.Status.ContainerStatuses[0].LastTerminationState.Terminated =
		&corev1.ContainerStateTerminated{FinishedAt: metav1.NewTime(t0.Add(-time.Minute))}
	quota := testDeploy("i", "1", 1, 0)
	quota.Status.Conditions = []appsv1.DeploymentCondition{{Type: appsv1.DeploymentReplicaFailure, Status: corev1.ConditionTrue, Message: "exceeded quota"}}

	for name, tc := range map[string]struct {
		d    *appsv1.Deployment
		pod  *corev1.Pod
		want health
		says string
	}{
		"ready":            {testDeploy("i", "1", 1, 1), testPod("p", "i", time.Hour, "", 0), healthy, ""},
		"between crashes":  {testDeploy("i", "1", 1, 1), justCrashed, uncertain, ""},
		"crash looping":    {testDeploy("i", "1", 1, 0), testPod("p", "i", time.Hour, "CrashLoopBackOff", 9), down, "keeps crashing (9 restarts"},
		"health check":     {testDeploy("i", "1", 1, 0), probed, degraded, "not passing its health check"},
		"some pods":        {testDeploy("i", "1", 3, 1), testPod("p", "i", time.Hour, "ImagePullBackOff", 0), degraded, "only 1 of 3 pods are ready: ImagePullBackOff"},
		"quota, no pods":   {quota, nil, down, "exceeded quota"},
		"no pods, no clue": {testDeploy("i", "1", 1, 0), nil, degraded, "no pods are ready"},
	} {
		w := workload{deploy: tc.d}
		if tc.pod != nil {
			w.pods = []corev1.Pod{*tc.pod}
		}
		if got, why := appHealth(w, t0); got != tc.want || !strings.Contains(why, tc.says) {
			t.Errorf("%s: %d %q", name, got, why)
		}
	}
}

func TestStepHealth(t *testing.T) {
	type step struct {
		at        int // seconds
		h         health
		undecided bool
		want      EventType
	}
	for name, steps := range map[string][]step{
		"down, then back":           {{0, down, false, ""}, {90, down, false, ""}, {120, down, false, EventAppUnhealthy}, {150, down, false, ""}, {180, healthy, false, ""}, {300, healthy, false, EventAppRecovered}, {330, healthy, false, ""}},
		"a blip":                    {{0, down, false, ""}, {90, healthy, false, ""}, {120, down, false, ""}, {210, down, false, ""}},
		"up between crashes":        {{0, down, false, ""}, {60, uncertain, false, ""}, {120, down, false, EventAppUnhealthy}, {150, uncertain, false, ""}, {600, uncertain, false, ""}},
		"relapse during recovery":   {{0, down, false, ""}, {120, down, false, EventAppUnhealthy}, {150, healthy, false, ""}, {210, down, false, ""}, {270, healthy, false, ""}, {330, healthy, false, ""}, {390, healthy, false, EventAppRecovered}},
		"some pods wait longer":     {{0, degraded, false, ""}, {270, degraded, false, ""}, {300, degraded, false, EventAppUnhealthy}},
		"deploying waits, to a cap": {{0, down, true, ""}, {600, down, true, ""}, {900, down, true, EventAppUnhealthy}},
	} {
		var s db.HealthState
		for _, st := range steps {
			var got EventType
			if s, got = stepHealth(s, st.h, st.undecided, t0.Add(time.Duration(st.at)*time.Second)); got != st.want {
				t.Errorf("%s at %ds: %q, want %q", name, st.at, got, st.want)
			}
		}
	}
}

// monitorHarness runs passes over a fake cluster and reports what each stretch announced.
func monitorHarness(t *testing.T) (run func(time.Duration) string, put func(*appsv1.Deployment, ...*corev1.Pod), store *memMonitorStore) {
	ctx, now := context.Background(), t0
	var sent sentEvents
	clock := func() time.Time { return now }
	store = &memMonitorStore{states: map[string]db.AlertState{}, rollouts: map[string]db.Rollout{}, health: map[string]db.HealthState{}, now: clock}
	m := &AppMonitor{store: store, notify: &sent, now: clock,
		lock: func(context.Context) (bool, func(), error) { return true, func() {}, nil }}
	put = func(d *appsv1.Deployment, pods ...*corev1.Pod) {
		cs := fake.NewSimpleClientset(d)
		for _, p := range pods {
			_, _ = cs.CoreV1().Pods(p.Namespace).Create(ctx, p, metav1.CreateOptions{})
		}
		m.k8s = &k8s.Client{Clientset: cs}
	}
	run = func(d time.Duration) string {
		t.Helper()
		for end := now.Add(d); now.Before(end); now = now.Add(monitorInterval) {
			if err := m.check(ctx); err != nil {
				t.Fatal(err)
			}
		}
		return sent.take()
	}
	return run, put, store
}

func TestHealthAnnouncements(t *testing.T) {
	expect := func(got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("sent %q, want %q", got, want)
		}
	}
	run, put, store := monitorHarness(t)
	crashing := func(image string) *corev1.Pod {
		p := testPod("p", image, 0, "CrashLoopBackOff", 9)
		p.CreationTimestamp = metav1.NewTime(store.now())
		return p
	}

	put(testDeploy("a:1", "1", 1, 1))
	expect(run(5*time.Minute), "")
	put(testDeploy("a:1", "1", 1, 0), crashing("a:1"))
	expect(run(time.Hour), "app.unhealthy shop/prod/api")
	put(testDeploy("a:1", "1", 1, 1))
	expect(run(time.Hour), "app.recovered shop/prod/api")

	// A failed deploy is one message, not two, and its recovery is still announced.
	put(testDeploy("a:2", "2", 1, 0), crashing("a:2"))
	expect(run(time.Hour), "deploy.failed shop/prod/api")
	put(testDeploy("a:3", "3", 1, 1))
	expect(run(time.Hour), "app.recovered shop/prod/api")

	// The old version survives a failed deploy, then goes down as well: that is news.
	put(testDeploy("a:4", "4", 1, 1), crashing("a:4"))
	store.rollouts["shop-prod/api"] = db.Rollout{Revision: "u1/4", Outcome: rolloutFailed, DecidedAt: store.now()}
	expect(run(time.Hour), "")
	put(testDeploy("a:4", "4", 1, 0), crashing("a:4"))
	expect(run(time.Hour), "app.unhealthy shop/prod/api")

	// Stopping it is neither an outage nor a recovery.
	put(testDeploy("a:4", "4", 0, 0))
	expect(run(time.Hour), "")
	if len(store.health) != 0 {
		t.Errorf("left %v", store.health)
	}
}

func TestFailedHealthCheckIsQuoted(t *testing.T) {
	event := func(pod, reason, message string, age time.Duration) *corev1.Event {
		return &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: pod + reason + age.String(), Namespace: "shop-prod"}, Reason: reason, Message: message,
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: pod}, LastTimestamp: metav1.NewTime(t0.Add(-age))}
	}
	m := &AppMonitor{now: func() time.Time { return t0 }, k8s: &k8s.Client{Clientset: fake.NewSimpleClientset(
		event("p", "Unhealthy", "Liveness probe failed: old", 5*time.Minute),
		event("p", "Unhealthy", "Liveness probe failed: HTTP 500", time.Minute),
		event("p", "BackOff", "restarting", time.Second),
		event("other", "Unhealthy", "someone else", time.Second),
	)}}
	pod := testPod("p", "i", time.Hour, "CrashLoopBackOff", 5)
	w := workload{deploy: testDeploy("i", "1", 1, 0), pods: []corev1.Pod{*pod}}
	if got := m.failedCheck(context.Background(), w); got != "" {
		t.Errorf("no health check, but got %q", got)
	}
	w.pods[0].Spec.Containers[0].LivenessProbe = &corev1.Probe{}
	if got := m.failedCheck(context.Background(), w); got != ". Its health check is failing: Liveness probe failed: HTTP 500" {
		t.Errorf("got %q", got)
	}
}
