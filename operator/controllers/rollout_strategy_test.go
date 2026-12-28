package controllers

import (
	"context"
	"reflect"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

// Two postgres servers on one volume both run, and neither sees what the other writes.
func TestAppsWithAVolumeStopBeforeTheyStart(t *testing.T) {
	ctx := context.Background()
	app, target := limitedApp("traefik", nil)
	target.Config.Name = "dev"
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).Build()
	r := &VestaAppReconciler{Client: c, Scheme: c.Scheme(), ConfigResolver: NewConfigResolver(c)}
	get := func() *appsv1.Deployment {
		var d appsv1.Deployment
		if err := c.Get(ctx, client.ObjectKey{Namespace: "shop-dev", Name: "web"}, &d); err != nil {
			t.Fatal(err)
		}
		return &d
	}
	reconciled := func() appsv1.DeploymentStrategy {
		if err := r.reconcileDeployment(ctx, app, target, nil, nil); err != nil {
			t.Fatal(err)
		}
		return get().Spec.Strategy
	}

	if got := reconciled(); got.Type != "" {
		t.Fatalf("without a volume: %+v", got)
	}
	// What Kubernetes fills in, and what somebody may have tuned by hand, stays.
	quarter := intstr.FromString("25%")
	rolling := appsv1.DeploymentStrategy{Type: appsv1.RollingUpdateDeploymentStrategyType, RollingUpdate: &appsv1.RollingUpdateDeployment{MaxSurge: &quarter, MaxUnavailable: &quarter}}
	d := get()
	d.Spec.Strategy = rolling
	if err := c.Update(ctx, d); err != nil {
		t.Fatal(err)
	}
	if got := reconciled(); !reflect.DeepEqual(got, rolling) {
		t.Errorf("changed an app without a volume: %+v", got)
	}

	// Kubernetes refuses Recreate alongside rolling update settings.
	app.Spec.Runtime.Volumes = []vestav1alpha1.VolumeMount{{Name: "data", PersistentVolumeClaim: &vestav1alpha1.PVCRef{ClaimName: "web-data"}}}
	if got := reconciled(); got.Type != appsv1.RecreateDeploymentStrategyType || got.RollingUpdate != nil {
		t.Errorf("with a volume: %+v", got)
	}
	app.Spec.Runtime.Volumes = nil
	if got := reconciled(); got.Type != "" {
		t.Errorf("after the volume went: %+v", got)
	}
}
