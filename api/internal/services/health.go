package services

import (
	"context"
	"fmt"
	"log"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kubernetes.getvesta.sh/api/internal/db"
)

const (
	// How long an app must be unhealthy before anyone is told. Being down with a definite
	// error is certain sooner than having too few pods, or pods that are still starting:
	// a moved pod or a slow start clears itself.
	downAfter     = 2 * time.Minute
	degradedAfter = 5 * time.Minute
	// A new version that is still coming up is the deploy check's to judge, which takes at
	// most ten minutes. Past this, it is not going to.
	undecidedAfter = 15 * time.Minute

	// recoveredAfter is how long an app must stay healthy to count as recovered.
	recoveredAfter = 2 * time.Minute
	// A crash-looping app looks healthy for a moment after each restart. Kubernetes waits up
	// to five minutes between restarts, so one this recent proves nothing.
	recentCrash = 5 * time.Minute
)

type health int

const (
	healthy   health = iota
	uncertain        // up, but it crashed moments ago
	degraded         // some pods are missing, or it is still starting
	down
)

// appHealth reports how an app is doing and, when it is not well, why.
func appHealth(w workload, now time.Time) (health, string) {
	want := int32(1)
	if w.deploy.Spec.Replicas != nil {
		want = *w.deploy.Spec.Replicas
	}
	ready := w.deploy.Status.ReadyReplicas
	if ready >= want {
		if crashedSince(w.pods, now.Add(-recentCrash)) {
			return uncertain, ""
		}
		return healthy, ""
	}

	why, definite := podTrouble(w.pods)
	if why == "" {
		for _, c := range w.deploy.Status.Conditions {
			if c.Type == appsv1.DeploymentReplicaFailure && c.Status == corev1.ConditionTrue {
				why, definite = ": pods could not be created: "+firstLineOf(c.Message), true
			}
		}
	}
	if ready > 0 {
		return degraded, fmt.Sprintf("only %d of %d pods are ready%s", ready, want, why)
	}
	if definite {
		return down, "no pods are ready" + why
	}
	return degraded, "no pods are ready" + why
}

func crashedSince(pods []corev1.Pod, t time.Time) bool {
	for i := range pods {
		for _, cs := range pods[i].Status.ContainerStatuses {
			if last := cs.LastTerminationState.Terminated; last != nil && last.FinishedAt.After(t) {
				return true
			}
		}
	}
	return false
}

// podTrouble explains pods that are not ready. definite means it is an error rather than a
// pod that may simply need longer.
func podTrouble(pods []corev1.Pod) (why string, definite bool) {
	for i := range pods {
		if podReady(&pods[i]) {
			continue
		}
		if failure := podFailure(&pods[i]); failure != "" {
			return ": " + failure, true
		}
		if s := unscheduled(&pods[i]); s != "" {
			why = s
			continue
		}
		if why != "" {
			continue
		}
		for _, cs := range pods[i].Status.ContainerStatuses {
			if cs.State.Running != nil && !cs.Ready && hasHealthCheck(pods[i], cs.Name) {
				why = ": the app is running but not passing its health check"
			}
		}
	}
	return why, false
}

// stepHealth moves one app's state forward and returns the event to announce, if any.
// undecided means its current version is still being rolled out.
func stepHealth(prev db.HealthState, h health, undecided bool, now time.Time) (db.HealthState, EventType) {
	next := prev
	unwell := h == degraded || h == down
	switch {
	case h == uncertain:
		return next, ""
	case prev.Reported && unwell:
		next.Since = nil
		return next, ""
	case prev.Reported:
		if next.Since == nil {
			next.Since = &now
		}
		if now.Sub(*next.Since) >= recoveredAfter {
			next.Reported, next.Since = false, nil
			return next, EventAppRecovered
		}
		return next, ""
	case !unwell:
		next.Since = nil
		return next, ""
	}

	if next.Since == nil {
		next.Since = &now
	}
	wait := degradedAfter
	if h == down {
		wait = downAfter
	}
	if undecided {
		wait = undecidedAfter
	}
	if now.Sub(*next.Since) < wait {
		return next, ""
	}
	next.Reported, next.Since = true, nil
	return next, EventAppUnhealthy
}

func (m *AppMonitor) checkHealth(ctx context.Context, workloads []workload) error {
	rollouts, err := m.store.RolloutOutcomes(ctx)
	if err != nil {
		return err
	}
	saved, err := m.store.ListHealthStates(ctx)
	if err != nil {
		return err
	}
	states := map[string]db.HealthState{}
	for _, s := range saved {
		states[s.Namespace+"/"+s.AppID] = s
	}

	for _, w := range workloads {
		if w.deploy.Spec.Replicas != nil && *w.deploy.Spec.Replicas == 0 {
			continue // stopped or asleep on purpose; its state is dropped below
		}
		prev, had := states[w.key()]
		delete(states, w.key())
		if !had {
			prev = db.HealthState{Namespace: w.deploy.Namespace, AppID: w.app()}
		}

		rollout := rollouts[w.key()]
		decided := rollout.Revision == rolloutRevision(w.deploy)
		h, why := appHealth(w, m.now())
		next, event := stepHealth(prev, h, !decided, m.now())

		switch {
		case !next.Reported && next.Since == nil:
			if had {
				err = m.store.DeleteHealthState(ctx, next)
			}
		case !had || !sameHealth(prev, next):
			err = m.store.SaveHealthState(ctx, next)
		}
		if err != nil {
			return err
		}

		message := fmt.Sprintf("%s in %s is healthy again", w.app(), w.env)
		if event == EventAppUnhealthy {
			// Trouble that began before its deploy was declared failed is that same failure,
			// which has been announced. Its recovery still will be.
			if decided && rollout.Outcome == rolloutFailed && !prev.Since.After(rollout.DecidedAt) {
				continue
			}
			message = fmt.Sprintf("%s in %s is unhealthy: %s", w.app(), w.env, why+m.failedCheck(ctx, w))
		}
		if event != "" {
			m.notify.Send(ctx, NotificationEvent{Type: event, ProjectID: w.project, AppID: w.app(), Environment: w.env, Message: message})
		}
	}

	for _, s := range states {
		if err := m.store.DeleteHealthState(ctx, s); err != nil {
			log.Printf("[monitor] clearing health state: %v", err)
		}
	}
	return nil
}

// failedCheck quotes the latest failed health check of an app's pods. Kubernetes restarts an
// app that fails its check, which otherwise looks just like the app crashing by itself.
func (m *AppMonitor) failedCheck(ctx context.Context, w workload) string {
	checked := map[string]bool{}
	for _, p := range w.pods {
		for _, c := range p.Spec.Containers {
			if hasHealthCheck(p, c.Name) {
				checked[p.Name] = true
			}
		}
	}
	if len(checked) == 0 {
		return ""
	}
	events, err := m.k8s.Clientset.CoreV1().Events(w.deploy.Namespace).List(ctx, metav1.ListOptions{FieldSelector: "reason=Unhealthy"})
	if err != nil {
		return "" // an extra; the announcement goes out without it
	}
	var latest time.Time
	message := ""
	for _, e := range events.Items {
		if e.Reason != "Unhealthy" || !checked[e.InvolvedObject.Name] {
			continue
		}
		if e.LastTimestamp.After(latest) && m.now().Sub(e.LastTimestamp.Time) < undecidedAfter {
			latest, message = e.LastTimestamp.Time, firstLineOf(e.Message)
		}
	}
	if message == "" {
		return ""
	}
	return ". Its health check is failing: " + message
}

func sameHealth(a, b db.HealthState) bool {
	return a.Reported == b.Reported && (a.Since == nil) == (b.Since == nil) && (a.Since == nil || a.Since.Equal(*b.Since))
}
