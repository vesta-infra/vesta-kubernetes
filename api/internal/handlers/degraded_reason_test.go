package handlers

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

func TestDiagnosePodForAPINamesTheRealCause(t *testing.T) {
	ready := corev1.ContainerStatus{Name: "app", Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}
	exited := corev1.ContainerStatus{Name: "app", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed"}}}
	recovering := corev1.ContainerStatus{Name: "app", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137}}}

	lostNode := pod("web-1", ready)
	lostNode.Spec.NodeName = "node-b"
	lostNode.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}
	evicted := pod("web-1")
	evicted.Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: "The node was low on resource: memory."}

	for _, tc := range []struct {
		pod             corev1.Pod
		reason, message string
	}{
		{pod("web-1", exited), "ContainerExited", "keep running"},
		{pod("web-1", recovering), "ContainerNotReady", "memory limit"},
		{lostNode, "PodNotReady", "node-b"},
		{evicted, "Evicted", "low on resource"},
	} {
		got := diagnosePodForAPI(tc.pod)
		if len(got) != 1 || got[0].Reason != tc.reason || !strings.Contains(got[0].Message, tc.message) || got[0].Hint == "" {
			t.Errorf("%s: %+v", tc.reason, got)
		}
	}

	withInit := pod("web-1", ready)
	exited.Name = "setup"
	withInit.Status.InitContainerStatuses = []corev1.ContainerStatus{exited}
	if got := diagnosePodForAPI(withInit); len(got) != 0 {
		t.Errorf("a finished init container is normal: %+v", got)
	}
}

func TestNotReadyQuotesTheNewestHealthCheckFailure(t *testing.T) {
	unhealthy := func(podName, container, message string) corev1.Event {
		return corev1.Event{Reason: "Unhealthy", Message: message,
			InvolvedObject: corev1.ObjectReference{Name: podName, FieldPath: "spec.containers{" + container + "}"}}
	}
	issues := []diagnosticIssue{{Reason: "ContainerNotReady", Message: "Not ready", Pod: "web-1", Container: "app"}}
	addProbeFailures(issues, []corev1.Event{
		unhealthy("web-2", "app", "another pod"), unhealthy("web-1", "proxy", "another container"),
		unhealthy("web-1", "app", "Readiness probe failed: HTTP probe failed with statuscode: 404"), unhealthy("web-1", "app", "older"),
	})
	if want := "Not ready. Readiness probe failed: HTTP probe failed with statuscode: 404"; issues[0].Message != want {
		t.Errorf("got %q", issues[0].Message)
	}
}

func TestMissingReplicasAreReportedOnlyWhenUnexplained(t *testing.T) {
	two := int32(2)
	deploy := &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: &two}, Status: appsv1.DeploymentStatus{AvailableReplicas: 1}}

	if got := diagnoseDeploymentForAPI(deploy, []diagnosticIssue{{Severity: "info"}}); len(got) != 1 || got[0].Reason != "ReplicasUnavailable" {
		t.Errorf("unexplained: %+v", got)
	}
	if got := diagnoseDeploymentForAPI(deploy, []diagnosticIssue{{Severity: "error"}}); len(got) != 0 {
		t.Errorf("already explained: %+v", got)
	}
	deploy.Status.Conditions = []appsv1.DeploymentCondition{{Type: appsv1.DeploymentReplicaFailure, Status: corev1.ConditionTrue,
		Reason: "FailedCreate", Message: "exceeded quota: cpu"}}
	if got := diagnoseDeploymentForAPI(deploy, nil); len(got) != 1 || !strings.Contains(got[0].Message, "exceeded quota") {
		t.Errorf("quota: %+v", got)
	}
}
