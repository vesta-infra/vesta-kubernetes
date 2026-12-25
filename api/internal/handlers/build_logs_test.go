package handlers

import (
	"context"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/k8s"
)

func nixpacksPod(phase corev1.PodPhase, generate, build corev1.ContainerState) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: vestaSystemNS},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "generate"}},
			Containers:     []corev1.Container{{Name: "build"}},
		},
		Status: corev1.PodStatus{
			Phase:                 phase,
			InitContainerStatuses: []corev1.ContainerStatus{{Name: "generate", State: generate}},
			ContainerStatuses:     []corev1.ContainerStatus{{Name: "build", State: build}},
		},
	}
}

// Most nixpacks failures are in the init container, whose output used to be unreachable.
func TestFailedPreparationStepIsReadAndTheBuildStepIsNot(t *testing.T) {
	pod := nixpacksPod(corev1.PodFailed,
		corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}},
		corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}})

	if got := buildSteps(pod); !reflect.DeepEqual(got, []string{"generate", "build"}) {
		t.Errorf("steps %q", got)
	}
	if started, _ := buildStepStarted(pod, "generate"); !started {
		t.Error("the failed step counts as not started, so its logs are hidden")
	}
	if started, reason := buildStepStarted(pod, "build"); started || reason != "PodInitializing" {
		t.Errorf("build step: started=%v reason=%q", started, reason)
	}

	// Following the logs must end rather than wait for a step that will never run.
	h := &Handler{K8s: &k8s.Client{Clientset: fake.NewSimpleClientset(&pod)}}
	if !h.waitForBuildStep(context.Background(), "p", "generate") {
		t.Error("did not follow the step that failed")
	}
	if h.waitForBuildStep(context.Background(), "p", "build") {
		t.Error("followed a step that never ran")
	}
}
