package controllers

import (
	"context"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

func reconcilerWith(objs ...client.Object) *VestaAppReconciler {
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = vestav1alpha1.AddToScheme(scheme)
	return &VestaAppReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build(), Scheme: scheme, ConfigResolver: &ConfigResolver{}}
}

func TestCronJobsWaitOnlyForTheFirstStart(t *testing.T) {
	for name, tc := range map[string]struct {
		desired string
		waiting bool
		suspend bool
	}{
		"created, never started":         {"stopped", true, true},
		"ran before, stopped since":      {"stopped", false, false},
		"running":                        {"running", false, false},
		"woken without the mark removed": {"running", true, false},
		"app from before this existed":   {"", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			app := &vestav1alpha1.VestaApp{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "vesta-system"}}
			app.Spec.Project = "shop"
			app.Spec.DesiredState = tc.desired
			app.Spec.Image = &vestav1alpha1.ImageConfig{Repository: "nginx", Tag: "1"}
			app.Spec.Cronjobs = []vestav1alpha1.CronjobConfig{{Name: "tidy", Schedule: "* * * * *", Command: "true"}}
			if tc.waiting {
				app.Annotations = map[string]string{awaitingFirstStartAnnotation: "true"}
			}
			r := reconcilerWith()
			target := targetEnv{Namespace: "shop-dev", Config: vestav1alpha1.AppEnvironmentConfig{Name: "dev"}}
			if err := r.reconcileCronJobs(context.Background(), app, target, nil, nil); err != nil {
				t.Fatal(err)
			}
			var cj batchv1.CronJob
			if err := r.Get(context.Background(), client.ObjectKey{Namespace: "shop-dev", Name: "web-tidy"}, &cj); err != nil {
				t.Fatal(err)
			}
			if *cj.Spec.Suspend != tc.suspend {
				t.Errorf("suspended = %v, want %v", *cj.Spec.Suspend, tc.suspend)
			}
		})
	}
}

// The API gives a cloned environment a single blank hostname so it does not pick up the
// app-level one.
func TestBlankHostnameMeansNoIngress(t *testing.T) {
	app := &vestav1alpha1.VestaApp{ObjectMeta: metav1.ObjectMeta{Name: "web"}}
	app.Spec.Ingress = &vestav1alpha1.IngressConfig{Domain: "example.com"}
	r := reconcilerWith()
	target := targetEnv{Namespace: "shop-qa", Config: vestav1alpha1.AppEnvironmentConfig{
		Name: "qa", Ingress: &vestav1alpha1.IngressOverride{Domains: []string{""}}}}
	if err := r.reconcileIngress(context.Background(), app, target); err != nil {
		t.Fatal(err)
	}
	var list networkingv1.IngressList
	if err := r.List(context.Background(), &list); err != nil || len(list.Items) != 0 {
		t.Errorf("%d ingresses, err %v", len(list.Items), err)
	}
}
