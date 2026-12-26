package controllers

import (
	"context"
	"strings"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

type dashboardRig struct {
	t *testing.T
	c client.Client
}

func newDashboardRig(t *testing.T, class string, annotations map[string]string, objects ...client.Object) *dashboardRig {
	ing := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "vesta-ui", Namespace: "vesta-system", Annotations: annotations,
			Labels: map[string]string{"app.kubernetes.io/part-of": "vesta", "app.kubernetes.io/component": "ui"}},
		Spec: networkingv1.IngressSpec{IngressClassName: &class},
	}
	return &dashboardRig{t, fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(append(objects, ing)...).
		WithStatusSubresource(&vestav1alpha1.VestaMiddleware{}).Build()}
}

func (d *dashboardRig) ingress() *networkingv1.Ingress {
	d.t.Helper()
	var ing networkingv1.Ingress
	if err := d.c.Get(context.Background(), client.ObjectKey{Namespace: "vesta-system", Name: "vesta-ui"}, &ing); err != nil {
		d.t.Fatal(err)
	}
	return &ing
}

func (d *dashboardRig) annotate(key, value string) {
	d.t.Helper()
	ing := d.ingress()
	if ing.Annotations == nil {
		ing.Annotations = map[string]string{}
	}
	ing.Annotations[key] = value
	if err := d.c.Update(context.Background(), ing); err != nil {
		d.t.Fatal(err)
	}
}

func (d *dashboardRig) dashboard() ctrl.Result {
	d.t.Helper()
	res, err := (&DashboardMiddlewareReconciler{d.c}).Reconcile(context.Background(),
		ctrl.Request{NamespacedName: client.ObjectKeyFromObject(d.ingress())})
	if err != nil {
		d.t.Fatal(err)
	}
	return res
}

func (d *dashboardRig) middleware(name string) {
	d.t.Helper()
	if _, err := (&VestaMiddlewareReconciler{Client: d.c, Scheme: d.c.Scheme()}).Reconcile(context.Background(),
		ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "vesta-system", Name: name}}); err != nil {
		d.t.Fatal(err)
	}
}

func (d *dashboardRig) projected(name string) bool {
	o := &unstructured.Unstructured{}
	o.SetGroupVersionKind(traefikMiddlewareGVK())
	return d.c.Get(context.Background(), client.ObjectKey{Namespace: "vesta-system", Name: "vmw-" + name}, o) == nil
}

func allowList(name string, ranges ...string) *vestav1alpha1.VestaMiddleware {
	return mwObj(name, vestav1alpha1.VestaMiddlewareSpec{Type: "ipAllowList", IPAllowList: &vestav1alpha1.IPAllowListMiddleware{SourceRange: ranges}})
}

func TestDashboardMiddlewaresOnTraefik(t *testing.T) {
	d := newDashboardRig(t, "traefik", map[string]string{traefikRouterMiddlewares: "kube-system-mine@kubernetescrd", "keep": "me"},
		allowList("office", "10.0.0.0/8"), allowList("vpn", "10.1.0.0/16"))
	route := func() string { return d.ingress().Annotations[traefikRouterMiddlewares] }
	const mine = "kube-system-mine@kubernetescrd"
	const office, vpn = "vesta-system-vmw-office@kubernetescrd", "vesta-system-vmw-vpn@kubernetescrd"

	d.dashboard()
	if _, touched := d.ingress().Annotations[dashboardAppliedAnnotation]; touched {
		t.Error("an Ingress nobody chose middlewares for was changed")
	}

	// Naming a middleware before it exists would take the dashboard down.
	d.annotate(dashboardMiddlewaresAnnotation, "vpn,office")
	d.middleware("vpn")
	if res := d.dashboard(); res.RequeueAfter == 0 || route() != mine {
		t.Fatalf("applied before every projection exists: %q", route())
	}
	d.middleware("office")
	d.dashboard()
	if want := vpn + "," + office + "," + mine; route() != want {
		t.Fatalf("route = %q, want %q", route(), want)
	}
	version := d.ingress().ResourceVersion
	d.dashboard()
	if d.ingress().ResourceVersion != version {
		t.Error("a second pass wrote again")
	}

	// A Helm upgrade puts its own value back.
	d.annotate(traefikRouterMiddlewares, "kube-system-new@kubernetescrd")
	d.dashboard()
	if want := vpn + "," + office + ",kube-system-new@kubernetescrd"; route() != want {
		t.Fatalf("after an upgrade: %q", route())
	}

	// A projection goes only once the Ingress has stopped naming it.
	d.annotate(dashboardMiddlewaresAnnotation, "office")
	d.middleware("vpn")
	if !d.projected("vpn") {
		t.Fatal("withdrawn while still named")
	}
	d.dashboard()
	d.middleware("vpn")
	if d.projected("vpn") || !d.projected("office") {
		t.Error("the detached one should be gone and the other kept")
	}

	d.annotate(dashboardMiddlewaresAnnotation, "")
	d.dashboard()
	got := d.ingress().Annotations
	if len(got) != 2 || got[traefikRouterMiddlewares] != "kube-system-new@kubernetescrd" || got["keep"] != "me" {
		t.Errorf("not put back as it was: %v", got)
	}
}

func TestDashboardMiddlewaresOnNginx(t *testing.T) {
	d := newDashboardRig(t, "nginx", map[string]string{nginxWhitelist: "10.0.0.0/8", dashboardMiddlewaresAnnotation: "office"},
		allowList("office", "10.1.0.0/16", "192.0.2.1"))
	allowed := func() string { return d.ingress().Annotations[nginxWhitelist] }
	d.dashboard()
	if allowed() != "10.1.0.0/16" {
		t.Fatalf("allowed %q", allowed())
	}

	// Widening the middleware has to widen the result, so it cannot build on its own output.
	var mw vestav1alpha1.VestaMiddleware
	if err := d.c.Get(context.Background(), client.ObjectKey{Namespace: "vesta-system", Name: "office"}, &mw); err != nil {
		t.Fatal(err)
	}
	mw.Spec.IPAllowList.SourceRange = []string{"10.2.0.0/16", "10.1.0.0/16"}
	if err := d.c.Update(context.Background(), &mw); err != nil {
		t.Fatal(err)
	}
	d.dashboard()
	if allowed() != "10.2.0.0/16,10.1.0.0/16" {
		t.Errorf("after an edit: %q", allowed())
	}

	d.annotate(dashboardMiddlewaresAnnotation, "")
	d.dashboard()
	if got := d.ingress().Annotations; len(got) != 1 || allowed() != "10.0.0.0/8" {
		t.Errorf("not put back as it was: %v", got)
	}
}

func TestDashboardLeavesOutWhatWouldBreakIt(t *testing.T) {
	raw := func(name, body string) *vestav1alpha1.VestaMiddleware {
		return mwObj(name, vestav1alpha1.VestaMiddlewareSpec{Type: "raw", Raw: &apiextensionsv1.JSON{Raw: []byte(body)}})
	}
	objects := []client.Object{
		mwObj("password", vestav1alpha1.VestaMiddlewareSpec{Type: "basicAuth", BasicAuth: &vestav1alpha1.BasicAuthMiddleware{SecretName: "s"}}),
		raw("digest", `{"digestAuth":{"secret":"s"}}`), raw("sso", `{"forwardAuth":{"address":"http://sso"}}`),
	}
	d := newDashboardRig(t, "traefik", map[string]string{dashboardMiddlewaresAnnotation: "password,digest,gone,sso"}, objects...)
	for _, name := range []string{"password", "digest", "sso"} {
		d.middleware(name)
	}
	d.dashboard()
	if got := d.ingress().Annotations[traefikRouterMiddlewares]; got != "vesta-system-vmw-sso@kubernetescrd" {
		t.Errorf("route = %q", got)
	}
	if d.projected("password") {
		t.Error("projected a middleware the dashboard does not use")
	}
	if !strings.Contains(d.ingress().Annotations[dashboardAppliedAnnotation], `"for":"password,digest,gone,sso"`) {
		t.Error("not marked as done")
	}
}
