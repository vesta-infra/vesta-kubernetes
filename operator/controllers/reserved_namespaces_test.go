package controllers

import (
	"context"
	"reflect"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

// These exist in the cluster already, however they got there.
func TestNothingRunsInVestasOwnNamespace(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = vestav1alpha1.AddToScheme(scheme)
	labels := map[string]string{"kubernetes.getvesta.sh/project": "vesta", "kubernetes.getvesta.sh/app": "vesta-api"}
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: "vesta-system", Labels: labels}
	}
	record := func(name string) *vestav1alpha1.VestaEnvironment {
		return &vestav1alpha1.VestaEnvironment{ObjectMeta: meta(name), Spec: vestav1alpha1.VestaEnvironmentSpec{Project: "vesta"}}
	}
	// Named like the control plane's own Deployment, which cleaning up would delete.
	app := &vestav1alpha1.VestaApp{ObjectMeta: meta("vesta-api"), Spec: vestav1alpha1.VestaAppSpec{Project: "vesta",
		Ingress:      &vestav1alpha1.IngressConfig{Middlewares: []string{"gate"}},
		Environments: []vestav1alpha1.AppEnvironmentConfig{{Name: "dev"}, {Name: "system"}}}}
	app.Finalizers = []string{vestaAppFinalizer}
	addon := &vestav1alpha1.VestaAddon{ObjectMeta: meta("db"), Spec: vestav1alpha1.VestaAddonSpec{Type: "redis", Project: "vesta", Environment: "system"}}
	addon.Finalizers = []string{addonFinalizer}
	controlPlane := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "vesta-api", Namespace: "vesta-system"}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(app, addon, controlPlane, record("dev"), record("system")).
		WithStatusSubresource(&vestav1alpha1.VestaApp{}, &vestav1alpha1.VestaAddon{}, &vestav1alpha1.VestaEnvironment{}).Build()
	apps := &VestaAppReconciler{Client: c, Scheme: scheme, ConfigResolver: &ConfigResolver{Client: c}}
	request := func(o client.Object) ctrl.Request { return ctrl.Request{NamespacedName: client.ObjectKeyFromObject(o)} }

	if _, err := apps.Reconcile(ctx, request(app)); err == nil {
		t.Error("the app was accepted")
	}
	everywhere := &vestav1alpha1.VestaApp{ObjectMeta: meta("all"), Spec: vestav1alpha1.VestaAppSpec{Project: "vesta"}}
	for _, a := range []*vestav1alpha1.VestaApp{app, everywhere} {
		targets, err := apps.resolveTargetNamespaces(ctx, a)
		if err != nil || len(targets) != 1 || targets[0].Namespace != "vesta-dev" {
			t.Errorf("%s runs in %+v, %v", a.Name, targets, err)
		}
		if got := (&VestaLogDrainReconciler{Client: c}).namespacesForApp(ctx, a); !reflect.DeepEqual(got, []string{"vesta-dev"}) {
			t.Errorf("logs of %s are read from %v", a.Name, got)
		}
	}
	for _, spec := range []vestav1alpha1.VestaLogDrainSpec{{Project: "vesta"}, {Project: "vesta", Environment: "system"}} {
		for _, ns := range (&VestaLogDrainReconciler{Client: c}).namespacesForScope(ctx, spec) {
			if ns != "vesta-dev" {
				t.Errorf("a log drain for %+v reads %s", spec, ns)
			}
		}
	}

	middlewares := &VestaMiddlewareReconciler{Client: c, Scheme: scheme}
	if got, err := middlewares.namespacesReferencing(ctx, "gate"); err != nil || !reflect.DeepEqual(got, []string{"vesta-dev"}) {
		t.Errorf("a middleware is copied to %v, %v", got, err)
	}

	if err := apps.cleanupApp(ctx, app); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(controlPlane), &appsv1.Deployment{}); err != nil {
		t.Errorf("deleting the app took the control plane with it: %v", err)
	}

	addons := &VestaAddonReconciler{Client: c, Scheme: scheme}
	if _, err := addons.Reconcile(ctx, request(addon)); err != nil {
		t.Fatal(err)
	}
	pinned := *addon
	pinned.Spec.Environment = ""
	if got, err := addons.targetNamespaces(ctx, &pinned); err != nil || !reflect.DeepEqual(got, []string{"vesta-dev"}) {
		t.Errorf("an add-on for the project runs in %v, %v", got, err)
	}
	environments := &VestaEnvironmentReconciler{Client: c, Scheme: scheme}
	if _, err := environments.Reconcile(ctx, request(record("system"))); err != nil {
		t.Fatal(err)
	}
	var sets appsv1.StatefulSetList
	var namespaces corev1.NamespaceList
	if err := c.List(ctx, &sets); err != nil || len(sets.Items) != 0 {
		t.Errorf("add-on created %d databases, %v", len(sets.Items), err)
	}
	if err := c.List(ctx, &namespaces); err != nil || len(namespaces.Items) != 0 {
		t.Errorf("created %d namespaces, %v", len(namespaces.Items), err)
	}
}
