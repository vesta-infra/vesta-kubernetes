package controllers

import (
	"context"
	stderrors "errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

// Which Secrets may be copied out of vesta-system.
//
// That namespace also holds the platform's own keys. Whoever can edit an app chooses the
// names it refers to and can read what lands in its namespace, so a name alone is never
// reason enough to copy.

const registryCopyLabel = "registry-copy"

// errNotIssuedCredentials means a middleware claims a Secret Vesta did not create for it.
var errNotIssuedCredentials = stderrors.New(
	"the credentials Secret is not one Vesta created for this middleware; set its users again")

// managedCredentials reads the Secret Vesta created for a basicAuth middleware. The name is
// the one the API derives in credentialsSecretName, and the two must agree.
func managedCredentials(ctx context.Context, c client.Reader, mw *vestav1alpha1.VestaMiddleware) (*corev1.Secret, error) {
	name := "vmw-" + mw.Name + "-auth"
	if mw.Spec.BasicAuth == nil || mw.Spec.BasicAuth.SecretName != name {
		return nil, errNotIssuedCredentials
	}
	var source corev1.Secret
	if err := c.Get(ctx, client.ObjectKey{Namespace: middlewareHomeNamespace, Name: name}, &source); err != nil {
		return nil, err
	}
	if source.Labels[middlewareOfLabel] != mw.Name {
		return nil, errNotIssuedCredentials
	}
	return &source, nil
}

// pullSecretRefusal says why a Secret may not be copied for a project's apps, or "".
//
// Only an explicit project scope restricts: a credential with no scope predates the field
// and has to keep working for the apps that already pull with it. One with no VestaSecret
// was put there by whoever runs the cluster.
func (r *VestaAppReconciler) pullSecretRefusal(ctx context.Context, src *corev1.Secret, project string) (string, error) {
	if src.Type != corev1.SecretTypeDockerConfigJson && src.Type != corev1.SecretTypeDockercfg {
		return "it is not a registry credential", nil
	}
	var vs vestav1alpha1.VestaSecret
	if err := r.Get(ctx, client.ObjectKeyFromObject(src), &vs); err != nil {
		if errors.IsNotFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("read scope of pull secret %s: %w", src.Name, err)
	}
	if vs.Spec.Scope == "project" && vs.Spec.Project != project {
		return "it belongs to another project", nil
	}
	return "", nil
}

// withdrawPullSecret removes a copy made before copies were checked. Only a copy: a Secret
// somebody put in the namespace themselves is left alone.
func (r *VestaAppReconciler) withdrawPullSecret(ctx context.Context, name, namespace string) error {
	if namespace == middlewareHomeNamespace {
		return nil
	}
	var existing corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &existing); err != nil {
		return client.IgnoreNotFound(err)
	}
	if existing.Labels["app.kubernetes.io/managed-by"] != "vesta-operator" ||
		existing.Labels["kubernetes.getvesta.sh/type"] != registryCopyLabel {
		return nil
	}
	return client.IgnoreNotFound(r.Delete(ctx, &existing))
}
