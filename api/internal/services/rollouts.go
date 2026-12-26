package services

import (
	"fmt"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

const (
	rolloutOK     = "ok"
	rolloutFailed = "failed"

	// rolloutGrace is how long a new pod may struggle before the deploy counts as failed. A
	// registry hiccup, or a tag deployed moments before CI finishes pushing it, clears itself.
	rolloutGrace = time.Minute
	// rolloutDeadline is how long a new pod may take to become ready. It matches the
	// Kubernetes default, which does not apply when an app is started from zero replicas.
	rolloutDeadline = 10 * time.Minute
	// rolloutStale is when a failure is too old to be news, so that upgrading Vesta does not
	// announce every app that was already broken.
	rolloutStale = time.Hour
	// crashRestarts tells a crash loop from an app that restarts while a dependency comes up.
	crashRestarts = 3
)

// rolloutRevision identifies one version of a Deployment's pods. The UID is included because
// a recreated Deployment counts its revisions from 1 again.
func rolloutRevision(d *appsv1.Deployment) string {
	return string(d.UID) + "/" + d.Annotations["deployment.kubernetes.io/revision"]
}

// judgeRollout decides how the current revision of a Deployment turned out: rolloutOK,
// rolloutFailed with the reason, or "" while it is undecided.
//
// Each revision is judged once and the caller remembers the answer, so an app that deployed
// well and broke a week later is not reported as a failed deploy.
func judgeRollout(d *appsv1.Deployment, pods []corev1.Pod, now time.Time) (outcome, reason string) {
	desired := int32(1)
	if d.Spec.Replicas != nil {
		desired = *d.Spec.Replicas
	}
	// Nothing is meant to run, or the status still describes the previous version.
	if desired == 0 || d.Status.ObservedGeneration < d.Generation {
		return "", ""
	}
	if d.Status.UpdatedReplicas >= desired && d.Status.AvailableReplicas >= desired && d.Status.Replicas == d.Status.UpdatedReplicas {
		return rolloutOK, ""
	}

	// The pod's own problem comes first: "image not found" is worth more than "took too long".
	if pod := newestPod(d, pods); pod != nil {
		age := now.Sub(pod.CreationTimestamp.Time)
		if age >= rolloutGrace && age < rolloutStale {
			if why := podFailure(pod); why != "" {
				return rolloutFailed, why
			}
			if age >= rolloutDeadline && !podReady(pod) {
				return rolloutFailed, "the new pod was not ready after 10 minutes" + unscheduled(pod)
			}
		}
	}

	for _, c := range d.Status.Conditions {
		switch {
		case c.Type == appsv1.DeploymentReplicaFailure && c.Status == corev1.ConditionTrue:
			if age := now.Sub(c.LastTransitionTime.Time); age >= rolloutGrace && age < rolloutStale {
				return rolloutFailed, "pods could not be created: " + firstLineOf(c.Message)
			}
		case c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse && c.Reason == "ProgressDeadlineExceeded":
			if now.Sub(c.LastUpdateTime.Time) < rolloutStale {
				return rolloutFailed, "the new version did not become ready in time"
			}
		}
	}
	return "", ""
}

// newestPod is the one that belongs to the version being rolled out. Old pods keep serving
// during a rollout and say nothing about how it is going, and one that was already broken
// must not count against the version sent to fix it, hence the image check.
func newestPod(d *appsv1.Deployment, pods []corev1.Pod) *corev1.Pod {
	var newest *corev1.Pod
	for i := range pods {
		if firstImage(pods[i].Spec) != firstImage(d.Spec.Template.Spec) {
			continue
		}
		if newest == nil || pods[i].CreationTimestamp.After(newest.CreationTimestamp.Time) {
			newest = &pods[i]
		}
	}
	return newest
}

func firstImage(spec corev1.PodSpec) string {
	if len(spec.Containers) == 0 {
		return ""
	}
	return spec.Containers[0].Image
}

func podFailure(pod *corev1.Pod) string {
	statuses := append(append([]corev1.ContainerStatus{}, pod.Status.InitContainerStatuses...), pod.Status.ContainerStatuses...)
	for _, cs := range statuses {
		w := cs.State.Waiting
		if w == nil {
			continue
		}
		switch w.Reason {
		case "ImagePullBackOff", "InvalidImageName", "CreateContainerConfigError", "CreateContainerError":
			if detail := firstLineOf(w.Message); detail != "" {
				return w.Reason + ": " + detail
			}
			return w.Reason
		case "CrashLoopBackOff":
			if cs.RestartCount < crashRestarts {
				continue
			}
			why := fmt.Sprintf("the app keeps crashing (%d restarts", cs.RestartCount)
			if t := cs.LastTerminationState.Terminated; t != nil {
				why += fmt.Sprintf(", exit code %d", t.ExitCode)
				if t.Reason != "" && t.Reason != "Error" {
					why += ", " + t.Reason
				}
			}
			return why + ")"
		}
	}
	return ""
}

func hasHealthCheck(pod corev1.Pod, container string) bool {
	for _, c := range pod.Spec.Containers {
		if c.Name == container {
			return c.ReadinessProbe != nil || c.LivenessProbe != nil
		}
	}
	return false
}

func podReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func unscheduled(pod *corev1.Pod) string {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Message != "" {
			return ": " + firstLineOf(c.Message)
		}
	}
	return ""
}

// firstLineOf keeps a message short enough for a chat notification.
func firstLineOf(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if r := []rune(s); len(r) > 300 {
		return string(r[:300]) + "…"
	}
	return s
}
