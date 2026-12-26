package controllers

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

// issuedSecret is the credentials Secret as the API writes it for a middleware.
func issuedSecret(middleware, users string) *corev1.Secret {
	s := secretObj(middlewareHomeNamespace, "vmw-"+middleware+"-auth", corev1.SecretTypeOpaque, map[string]string{"users": users})
	s.Labels = map[string]string{middlewareOfLabel: middleware}
	return s
}

func secretExists(t *testing.T, c client.Reader, ns, name string) bool {
	t.Helper()
	err := c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, &corev1.Secret{})
	if client.IgnoreNotFound(err) != nil {
		t.Fatal(err)
	}
	return err == nil
}

func TestPullSecretsCopiedOnlyWhenAllowed(t *testing.T) {
	const docker = corev1.SecretTypeDockerConfigJson
	credential := func(scope, project string) *vestav1alpha1.VestaSecret {
		return &vestav1alpha1.VestaSecret{ObjectMeta: metav1.ObjectMeta{Name: "s", Namespace: "vesta-system"},
			Spec: vestav1alpha1.VestaSecretSpec{Type: string(docker), Scope: scope, Project: project}}
	}
	for name, tc := range map[string]struct {
		kind corev1.SecretType
		vs   *vestav1alpha1.VestaSecret
		want bool
	}{
		"platform key":         {corev1.SecretTypeOpaque, nil, false},
		"certificate":          {corev1.SecretTypeTLS, nil, false},
		"created by hand":      {docker, nil, true},
		"legacy format":        {corev1.SecretTypeDockercfg, nil, true},
		"global":               {docker, credential("global", ""), true},
		"from before scopes":   {docker, credential("", ""), true},
		"this project's":       {docker, credential("project", "shop"), true},
		"another project's":    {docker, credential("project", "bank"), false},
		"scoped to no project": {docker, credential("project", ""), false},
	} {
		t.Run(name, func(t *testing.T) {
			for _, before := range []string{"nothing", "copy", "own"} {
				objs := []client.Object{secretObj("vesta-system", "s", tc.kind, map[string]string{"k": "v"})}
				if tc.vs != nil {
					objs = append(objs, tc.vs.DeepCopy())
				}
				if before != "nothing" {
					existing := secretObj("shop-dev", "s", tc.kind, map[string]string{"k": "old"})
					if before == "copy" {
						existing.Labels = map[string]string{"app.kubernetes.io/managed-by": "vesta-operator", "kubernetes.getvesta.sh/type": registryCopyLabel}
					}
					objs = append(objs, existing)
				}
				r := reconcilerWith(objs...)
				if err := r.copyPullSecrets(context.Background(), []corev1.LocalObjectReference{{Name: "s"}}, "shop", "shop-dev"); err != nil {
					t.Fatal(err)
				}
				// A refused name leaves only what the user put there.
				want := tc.want || before == "own"
				if got := secretExists(t, r, "shop-dev", "s"); got != want {
					t.Errorf("with %s there before: present = %v, want %v", before, got, want)
				}
				if !secretExists(t, r, "vesta-system", "s") {
					t.Error("the source was deleted")
				}
			}
		})
	}
}

func TestRefusedPullSecretDoesNotStopTheRest(t *testing.T) {
	r := reconcilerWith(secretObj("vesta-system", "jwt", corev1.SecretTypeOpaque, map[string]string{"JWT_SECRET": "x"}),
		secretObj("vesta-system", "ghcr", corev1.SecretTypeDockerConfigJson, map[string]string{".dockerconfigjson": "{}"}))
	if err := r.copyPullSecrets(context.Background(), []corev1.LocalObjectReference{{Name: "jwt"}, {Name: "ghcr"}}, "shop", "shop-dev"); err != nil {
		t.Fatal(err)
	}
	if secretExists(t, r, "shop-dev", "jwt") || !secretExists(t, r, "shop-dev", "ghcr") {
		t.Error("want only the registry credential copied")
	}
}

// Both controllers copy a middleware's credentials, and both must refuse the same ones.
func TestMiddlewareCredentialsMustBeItsOwn(t *testing.T) {
	jwt := secretObj(middlewareHomeNamespace, "vesta-api-jwt", corev1.SecretTypeOpaque, map[string]string{"JWT_SECRET": "x"})
	unlabelled := issuedSecret("gate", "a:h")
	unlabelled.Labels = nil

	for name, tc := range map[string]struct {
		secret *corev1.Secret
		want   bool
	}{
		"its own":                 {issuedSecret("gate", "a:h"), true},
		"a platform key":          {jwt, false},
		"another middleware's":    {issuedSecret("other", "a:h"), false},
		"right name, not Vesta's": {unlabelled, false},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			mw := mwObj("gate", vestav1alpha1.VestaMiddlewareSpec{Type: "basicAuth",
				BasicAuth: &vestav1alpha1.BasicAuthMiddleware{SecretName: tc.secret.Name, ManagedSecret: true}})

			// NGINX, with a copy left from before the check.
			stale := secretObj("shop-dev", "vmw-gate-nginx-auth", corev1.SecretTypeOpaque, map[string]string{"auth": "old"})
			nginx := reconcilerWith(mw.DeepCopy(), tc.secret.DeepCopy(), stale)
			if err := nginx.projectNginxAuth(ctx, mw, "shop-dev"); err != nil {
				t.Fatal(err)
			}
			if got := secretExists(t, nginx, "shop-dev", "vmw-gate-nginx-auth"); got != tc.want {
				t.Errorf("NGINX copy present = %v, want %v", got, tc.want)
			}

			// Traefik, through the whole reconcile. A nil mapper means it is installed.
			scheme := runtime.NewScheme()
			_ = clientgoscheme.AddToScheme(scheme)
			_ = vestav1alpha1.AddToScheme(scheme)
			app, _ := limitedApp("traefik", nil, "gate")
			old := secretObj("shop-dev", tc.secret.Name, corev1.SecretTypeOpaque, map[string]string{"k": "old"})
			old.Labels = map[string]string{middlewareOfLabel: "gate"}
			traefik := &VestaMiddlewareReconciler{Scheme: scheme, Client: fake.NewClientBuilder().WithScheme(scheme).
				WithObjects(mw.DeepCopy(), tc.secret.DeepCopy(), app, old).WithStatusSubresource(&vestav1alpha1.VestaMiddleware{}).Build()}
			if _, err := traefik.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(mw)}); err != nil {
				t.Fatal(err)
			}
			if got := secretExists(t, traefik, "shop-dev", tc.secret.Name); got != tc.want {
				t.Errorf("Traefik copy present = %v, want %v", got, tc.want)
			}
			if !secretExists(t, traefik, middlewareHomeNamespace, tc.secret.Name) {
				t.Error("the source was deleted")
			}
			var after vestav1alpha1.VestaMiddleware
			if err := traefik.Get(ctx, client.ObjectKeyFromObject(mw), &after); err != nil {
				t.Fatal(err)
			}
			if after.Status.Ready != tc.want || (!tc.want && !strings.Contains(after.Status.Reason, "not one Vesta created")) {
				t.Errorf("status %+v", after.Status)
			}
		})
	}
}
