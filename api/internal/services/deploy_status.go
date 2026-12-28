package services

import (
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

// What became of a deploy, as reported to whoever started it.
const (
	DeployDeploying  = "deploying"
	DeployRunning    = "running"
	DeployFailed     = "failed"
	DeploySuperseded = "superseded"
	DeployStopped    = "stopped"
)

// deploySettle is how long a pod without a readiness check must stay up before its deploy
// counts as running. Kubernetes calls such a pod ready the moment it starts, which is also
// true of one about to crash.
const deploySettle = 15 * time.Second

// DeployStatus says how rolling out tag is going, with the reason when it failed. An empty
// tag asks about whatever the Deployment holds now, which is what a restart needs.
//
// The image is compared first. Until the operator has acted, the Deployment still describes
// the previous version, and a healthy previous version must not pass for the new one.
func DeployStatus(d *appsv1.Deployment, pods []corev1.Pod, tag string, now time.Time) (status, reason string) {
	if tag != "" && !strings.HasSuffix(firstImage(d.Spec.Template.Spec), ":"+tag) {
		return DeployDeploying, ""
	}
	if d.Spec.Replicas != nil && *d.Spec.Replicas == 0 {
		return DeployStopped, ""
	}
	pods = livePods(pods)
	switch outcome, why := judgeRollout(d, pods, now); outcome {
	case rolloutFailed:
		return DeployFailed, why
	case rolloutOK:
		if pod := newestPod(d, pods); pod != nil && !settled(pod, now) {
			return DeployDeploying, ""
		}
		return DeployRunning, ""
	}
	return DeployDeploying, ""
}

func settled(pod *corev1.Pod, now time.Time) bool {
	if len(pod.Spec.Containers) > 0 && pod.Spec.Containers[0].ReadinessProbe != nil {
		return true
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue && now.Sub(c.LastTransitionTime.Time) >= deploySettle
		}
	}
	return false
}

// livePods leaves out pods on their way out, or finished, which say nothing about the app
// as it is now.
func livePods(pods []corev1.Pod) []corev1.Pod {
	var live []corev1.Pod
	for _, p := range pods {
		if p.DeletionTimestamp == nil && p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed {
			live = append(live, p)
		}
	}
	return live
}

// AppPodSelector selects an app's own pods, leaving out those of its cron jobs.
func AppPodSelector(app string) string { return appLabel + "=" + app + ",!" + cronjobLabel }
