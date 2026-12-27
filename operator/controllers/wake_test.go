package controllers

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

// Kubernetes stops autoscaling a Deployment at zero, so leaving the count to the autoscaler
// after a wake meant an autoscaled app never came back.
func TestWakingBringsPodsBack(t *testing.T) {
	two, three := int32(2), int32(3)
	for name, tc := range map[string]struct {
		env  vestav1alpha1.AppEnvironmentConfig
		want int32
	}{
		"autoscaled":                 {vestav1alpha1.AppEnvironmentConfig{Autoscale: &vestav1alpha1.AutoscaleConfig{Enabled: true, MinReplicas: &two, MaxReplicas: 5}}, 2},
		"autoscaled with no minimum": {vestav1alpha1.AppEnvironmentConfig{Autoscale: &vestav1alpha1.AutoscaleConfig{Enabled: true, MaxReplicas: 5}}, 1},
		"fixed":                      {vestav1alpha1.AppEnvironmentConfig{Replicas: &three}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			app, target := limitedApp("traefik", nil)
			tc.env.Name = "dev"
			target.Config = tc.env
			c := fake.NewClientBuilder().WithScheme(testScheme(t)).Build()
			r := &VestaAppReconciler{Client: c, Scheme: c.Scheme(), ConfigResolver: NewConfigResolver(c)}
			deployment := func() *appsv1.Deployment {
				var d appsv1.Deployment
				if err := c.Get(context.Background(), client.ObjectKey{Namespace: "shop-dev", Name: "web"}, &d); err != nil {
					t.Fatal(err)
				}
				return &d
			}
			in := func(state string) int32 {
				app.Spec.DesiredState = state
				if err := r.reconcileDeployment(context.Background(), app, target, nil, nil); err != nil {
					t.Fatal(err)
				}
				if n := deployment().Spec.Replicas; n != nil {
					return *n
				}
				return -1
			}
			for _, rest := range []string{"sleeping", "stopped"} {
				if got := in(rest); got != 0 {
					t.Fatalf("%s with %d replicas", rest, got)
				}
				if got := in("running"); got != tc.want {
					t.Errorf("back from %s with %d replicas, want %d", rest, got, tc.want)
				}
			}
			if tc.env.Autoscale == nil {
				return
			}
			// Once it runs, the count is the autoscaler's again.
			d, four := deployment(), int32(4)
			d.Spec.Replicas = &four
			if err := c.Update(context.Background(), d); err != nil {
				t.Fatal(err)
			}
			if got := in("running"); got != 4 {
				t.Errorf("fought the autoscaler: %d", got)
			}
		})
	}
}
