package controllers

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

func readyContainer() corev1.ContainerStatus {
	return corev1.ContainerStatus{Name: "app", Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}
}

// Each of these left an app Degraded with nothing, or the wrong thing, to explain it.
func TestDegradedAlwaysHasAReason(t *testing.T) {
	now := metav1.NewTime(time.Now())
	healthy := podWithContainer("web-1", readyContainer())

	exited := podWithContainer("web-2", corev1.ContainerStatus{Name: "app",
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed"}}})
	recovering := podWithContainer("web-2", corev1.ContainerStatus{Name: "app", RestartCount: 3,
		State:                corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137}}})
	lostNode := podWithContainer("web-2", readyContainer())
	lostNode.Spec.NodeName = "node-b"
	lostNode.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}
	evicted := podWithContainer("web-2", corev1.ContainerStatus{})
	evicted.Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: "The node was low on resource: memory."}
	leaving := podWithContainer("web-2", corev1.ContainerStatus{Name: "app",
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 143}}})
	leaving.DeletionTimestamp, leaving.Finalizers = &now, []string{"test/hold"}

	for name, tc := range map[string]struct {
		other   *corev1.Pod
		reason  string
		message string
	}{
		"replica missing":       {nil, "ReplicasUnavailable", "1 of 2 replicas"},
		"exited cleanly":        {&exited, "ContainerExited", "keep running"},
		"back from a crash":     {&recovering, "ContainerNotReady", "memory limit"},
		"node unreachable":      {&lostNode, "PodNotReady", "node-b"},
		"evicted, not replaced": {&evicted, "ReplicasUnavailable", "+1 other"},
		"shutting down":         {&leaving, "ReplicasUnavailable", "+1 other"},
	} {
		t.Run(name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			_ = clientgoscheme.AddToScheme(scheme)
			_ = vestav1alpha1.AddToScheme(scheme)
			app := &vestav1alpha1.VestaApp{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "vesta-system"}}
			app.Spec.Project = "shop"
			app.Spec.Environments = []vestav1alpha1.AppEnvironmentConfig{{Name: "prod"}}
			deploy := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop-prod"},
				Spec: appsv1.DeploymentSpec{Replicas: i32(2)}, Status: appsv1.DeploymentStatus{AvailableReplicas: 1}}
			objs := []client.Object{app, deploy}
			for _, p := range []*corev1.Pod{&healthy, tc.other} {
				if p != nil {
					p = p.DeepCopy()
					p.Namespace, p.Labels = "shop-prod", map[string]string{"kubernetes.getvesta.sh/app": "web"}
					objs = append(objs, p)
				}
			}
			r := &VestaAppReconciler{Scheme: scheme, Client: fake.NewClientBuilder().WithScheme(scheme).
				WithObjects(objs...).WithStatusSubresource(&vestav1alpha1.VestaApp{}).Build()}

			if err := r.updateStatus(context.Background(), client.ObjectKeyFromObject(app)); err != nil {
				t.Fatal(err)
			}
			var got vestav1alpha1.VestaApp
			if err := r.Get(context.Background(), client.ObjectKeyFromObject(app), &got); err != nil {
				t.Fatal(err)
			}
			if got.Status.Phase != "Degraded" || got.Status.Reason != tc.reason || !strings.Contains(got.Status.Message, tc.message) {
				t.Errorf("%s / %s / %s", got.Status.Phase, got.Status.Reason, got.Status.Message)
			}
		})
	}
}

func TestFinishedInitContainerIsNotAProblem(t *testing.T) {
	p := podWithContainer("web-1", readyContainer())
	p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "setup", Ready: true,
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed"}}}}
	if issues := diagnosePods("prod", []corev1.Pod{p}); len(issues) != 0 {
		t.Errorf("%+v", issues)
	}
}
