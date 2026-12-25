package controllers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

type VestaSecretReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// APIReader reads straight from the API server, bypassing the informer cache.
	//
	// Required for the password migration, which creates a Secret and then reads it back to
	// confirm the value is durably stored before clearing the original. The cached client
	// cannot do that: the informer has not observed the write yet, so the read returns
	// NotFound, the verification fails, and the migration errors on every reconcile forever
	// without ever completing.
	//
	// Nil falls back to the cached client, which keeps the zero value usable in tests.
	APIReader client.Reader

	// ECR exchanges an IAM access key for an Amazon ECR registry login. Nil means the real
	// AWS API; tests substitute a fake.
	ECR ECRTokenSource

	// Stores reads values kept outside the cluster.
	Stores *SecretStores
}

func (r *VestaSecretReconciler) ecrTokens() ECRTokenSource {
	if r.ECR != nil {
		return r.ECR
	}
	return AWSECRTokenSource{}
}

// reader returns the uncached reader when one is configured.
func (r *VestaSecretReconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

// +kubebuilder:rbac:groups=kubernetes.getvesta.sh,resources=vestasecrets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=kubernetes.getvesta.sh,resources=vestasecrets/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch;delete

func (r *VestaSecretReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var vs vestav1alpha1.VestaSecret
	if err := r.Get(ctx, req.NamespacedName, &vs); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// Move any plaintext password into a Secret before anything reads it. Ordered so that
	// the value is durably written and verified before the original is cleared -- a
	// credential lost here cannot be recovered from anywhere.
	if migrated, err := r.MigrateRegistryPassword(ctx, &vs); err != nil {
		logger.Error(err, "could not migrate registry password out of the CRD; "+
			"the plaintext is left in place and this will be retried", "secret", vs.Name)
	} else if migrated {
		logger.Info("moved registry password into a Secret", "secret", vs.Name,
			"passwordSecret", registryPasswordSecretName(vs.Name))
		// MigrateRegistryPassword updated vs in place from the object it patched, so there
		// is nothing to re-read. Re-reading through the cache is what produced
		// "the object has been modified" on the status update below: the cache still held
		// the pre-patch resourceVersion.
	}

	if vs.Spec.ExternalSecret != nil {
		return r.reconcileExternal(ctx, &vs)
	}

	logger.Info("reconciling VestaSecret", "name", vs.Name, "namespace", vs.Namespace)

	// Populated inside the mutate function below, which CreateOrUpdate may call more
	// than once; each call resets it before rebuilding the data map.
	var invalidKeys []string

	// Set when the Secret holds an ECR token: when to replace it, and when it expires.
	var ecrRefresh, ecrExpires time.Time

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      vs.Name,
			Namespace: vs.Namespace,
		},
	}

	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, secret, func() error {
		secret.Labels = map[string]string{
			"app.kubernetes.io/managed-by":       "vesta-operator",
			"kubernetes.getvesta.sh/project":     vs.Spec.Project,
			"kubernetes.getvesta.sh/app":         vs.Spec.App,
			"kubernetes.getvesta.sh/environment": vs.Spec.Environment,
		}
		secret.Type = corev1.SecretType(vs.Spec.Type)

		switch vs.Spec.Type {
		case "Opaque":
			secret.Data = make(map[string][]byte)
			invalidKeys = nil
			for k, v := range vs.Spec.Data {
				if !validSecretKey(k) {
					// Including this key would make the API server reject the whole
					// Secret, taking every valid key down with it.
					invalidKeys = append(invalidKeys, describeSecretKey(k))
					continue
				}
				secret.Data[k] = []byte(v)
			}
			sort.Strings(invalidKeys)

		case "kubernetes.io/dockerconfigjson":
			if vs.Spec.DockerConfig != nil {
				password, err := r.ResolveRegistryPassword(ctx, vs.Namespace, vs.Spec.DockerConfig)
				if err != nil {
					return fmt.Errorf("resolve registry password: %w", err)
				}
				if IsECRCredential(vs.Spec.DockerConfig) {
					ecrRefresh, ecrExpires, err = r.applyECRToken(ctx, secret, vs.Spec.DockerConfig, password)
					return errOrOwner(err, &vs, secret, r.Scheme)
				}
				clearECRAnnotations(secret)
				dockerJSON, err := buildDockerConfigJSON(vs.Spec.DockerConfig, password)
				if err != nil {
					return fmt.Errorf("build docker config: %w", err)
				}
				secret.Data = map[string][]byte{
					".dockerconfigjson": dockerJSON,
				}
			}

		case "kubernetes.io/tls":
			if vs.Spec.TLS != nil {
				secret.Data = map[string][]byte{
					"tls.crt": []byte(vs.Spec.TLS.Cert),
					"tls.key": []byte(vs.Spec.TLS.Key),
				}
			}
		}

		return controllerutil.SetControllerReference(&vs, secret, r.Scheme)
	})

	if err != nil {
		vs.Status.Synced = false
		vs.Status.InvalidKeys = invalidKeys
		_ = r.Status().Update(ctx, &vs)
		return ctrl.Result{RequeueAfter: 30 * time.Second}, err
	}

	if len(invalidKeys) > 0 {
		// Retrying cannot fix a malformed key, so report it and move on rather than
		// requeueing. The remaining keys are synced.
		logger.Info("skipped invalid secret keys; they cannot be stored in a Kubernetes Secret",
			"name", vs.Name, "namespace", vs.Namespace, "invalidKeys", invalidKeys)
	}

	vs.Status.Synced = true
	vs.Status.InvalidKeys = invalidKeys
	vs.Status.LastSyncedAt = time.Now().UTC().Format(time.RFC3339)
	vs.Status.SecretName = secret.Name
	vs.Status.TokenExpiresAt = ""
	// In case this secret used to come from a store.
	vs.Status.Message, vs.Status.Keys, vs.Status.LastAttemptAt = "", nil, ""
	if !ecrExpires.IsZero() {
		vs.Status.TokenExpiresAt = ecrExpires.UTC().Format(time.RFC3339)
	}
	if err := r.Status().Update(ctx, &vs); err != nil {
		return ctrl.Result{}, err
	}

	if !ecrRefresh.IsZero() {
		// Come back when the token is due for replacement. Nothing else would: the
		// credential itself does not change.
		return ctrl.Result{RequeueAfter: ecrRequeueAfter(ecrRefresh, time.Now())}, nil
	}
	return ctrl.Result{}, nil
}

// applyECRToken puts an ECR registry login into the pull Secret, reusing the one already
// there while it is valid for this key and not yet due for refresh.
func (r *VestaSecretReconciler) applyECRToken(
	ctx context.Context, secret *corev1.Secret, dc *vestav1alpha1.DockerSecretConfig, secretAccessKey string,
) (refreshAt, expiresAt time.Time, err error) {
	region, ok := ECRRegion(dc.Registry)
	if !ok {
		return time.Time{}, time.Time{}, fmt.Errorf(
			"%q is not an Amazon ECR registry; expected <account>.dkr.ecr.<region>.amazonaws.com", dc.Registry)
	}
	if dc.Username == "" || secretAccessKey == "" {
		return time.Time{}, time.Time{}, fmt.Errorf("an ECR credential needs an access key ID and a secret access key")
	}

	fingerprint := ecrFingerprint(dc.Registry, dc.Username, secretAccessKey)
	now := time.Now()
	if due, ok := reusableECRToken(secret.Annotations, secret.Data, fingerprint, now); ok {
		expires, _ := time.Parse(time.RFC3339, secret.Annotations[ecrExpiresAnnotation])
		return due, expires, nil
	}

	token, err := r.ecrTokens().Token(ctx, region, dc.Username, secretAccessKey)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	login := &vestav1alpha1.DockerSecretConfig{Registry: dc.Registry, Username: token.Username}
	dockerJSON, err := buildDockerConfigJSON(login, token.Password)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("build docker config: %w", err)
	}
	secret.Data = map[string][]byte{".dockerconfigjson": dockerJSON}

	refreshAt = ecrRefreshAt(now, token.ExpiresAt)
	if secret.Annotations == nil {
		secret.Annotations = map[string]string{}
	}
	secret.Annotations[ecrFingerprintAnnotation] = fingerprint
	secret.Annotations[ecrExpiresAnnotation] = token.ExpiresAt.UTC().Format(time.RFC3339)
	secret.Annotations[ecrRefreshAnnotation] = refreshAt.UTC().Format(time.RFC3339)
	return refreshAt, token.ExpiresAt, nil
}

// clearECRAnnotations drops token bookkeeping from a Secret whose credential is no longer an
// ECR key, so switching back to ECR later cannot reuse a token on the strength of them.
func clearECRAnnotations(secret *corev1.Secret) {
	for _, k := range []string{ecrFingerprintAnnotation, ecrExpiresAnnotation, ecrRefreshAnnotation} {
		delete(secret.Annotations, k)
	}
}

// errOrOwner finishes the mutate function: an error as is, otherwise the owner reference
// every generated Secret carries.
func errOrOwner(err error, vs *vestav1alpha1.VestaSecret, secret *corev1.Secret, scheme *runtime.Scheme) error {
	if err != nil {
		return err
	}
	return controllerutil.SetControllerReference(vs, secret, scheme)
}

// buildDockerConfigJSON renders the docker config the kubelet reads.
//
// The password arrives as an argument rather than being read off the spec, so this stays a
// pure function while the credential itself lives in a Secret.
func buildDockerConfigJSON(dc *vestav1alpha1.DockerSecretConfig, password string) ([]byte, error) {
	auth := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("%s:%s", dc.Username, password)))
	config := map[string]interface{}{
		"auths": map[string]interface{}{
			dc.Registry: map[string]string{
				"username": dc.Username,
				"password": password,
				"auth":     auth,
			},
		},
	}
	return json.Marshal(config)
}

func (r *VestaSecretReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&vestav1alpha1.VestaSecret{}).
		Owns(&corev1.Secret{}).
		// Reading from a store or AWS waits on the network, and one slow answer must not
		// hold up every other secret.
		WithOptions(controller.Options{MaxConcurrentReconciles: 4}).
		Complete(r)
}
