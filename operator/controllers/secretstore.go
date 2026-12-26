package controllers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
	"kubernetes.getvesta.sh/operator/vault"
)

// Secret values kept outside the cluster.
//
// A VestaSecretStore says where and how to sign in. A VestaSecret with an externalSecret
// says what to read. The values go only into the generated Kubernetes Secret, never into a
// Vesta object, so they are not in anything Vesta exports or shows.

const (
	secretStoreNamespace = "vesta-system"
	// syncRequestAnnotation asks for a read or a check now. Its value is compared with the
	// one last carried out rather than with a clock, since two machines' clocks differ.
	syncRequestAnnotation = "kubernetes.getvesta.sh/sync-request"
	credentialKey         = "credential"

	defaultStoreRefresh = 5 * time.Minute
	minStoreRefresh     = 30 * time.Second
	externalRetry       = time.Minute
	storeCheckInterval  = 5 * time.Minute
)

// SecretStores opens stores and keeps their sign-ins between reads.
type SecretStores struct {
	Client client.Reader
	// APIReader is uncached: a credential replaced a moment ago must not be read stale.
	APIReader client.Reader
	TokenFile string

	mu   sync.Mutex
	open map[string]openStore
}

type openStore struct {
	fingerprint string
	client      *vault.Client
}

// connect returns a client for a store, reusing the previous one until its settings change.
func (s *SecretStores) connect(ctx context.Context, store *vestav1alpha1.VestaSecretStore) (*vault.Client, error) {
	v := store.Spec.Vault
	if store.Spec.Provider != "vault" || v == nil {
		return nil, fmt.Errorf("store %q has no connection settings", store.Name)
	}
	cfg := vault.Config{
		Address: v.Address, Namespace: v.Namespace, Mount: v.Mount, KVVersion: int(v.KVVersion), CABundle: v.CABundle,
		Method: v.Auth.Method, AuthMount: v.Auth.MountPath, Role: v.Auth.Role, TokenFile: s.TokenFile,
	}
	if ref := v.Auth.CredentialRef; ref != nil {
		key := ref.Key
		if key == "" {
			key = credentialKey
		}
		var secret corev1.Secret
		if err := s.APIReader.Get(ctx, client.ObjectKey{Namespace: secretStoreNamespace, Name: ref.Name}, &secret); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, fmt.Errorf("the credential of store %q is missing; enter it again", store.Name)
			}
			return nil, err
		}
		cfg.Credential = string(secret.Data[key])
	}

	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	fingerprint := hex.EncodeToString(sum[:])

	s.mu.Lock()
	defer s.mu.Unlock()
	if open, ok := s.open[store.Name]; ok && open.fingerprint == fingerprint {
		return open.client, nil
	}
	c, err := vault.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("store %q: %w", store.Name, err)
	}
	if s.open == nil {
		s.open = map[string]openStore{}
	}
	s.open[store.Name] = openStore{fingerprint, c}
	return c, nil
}

func (s *SecretStores) forget(name string) {
	s.mu.Lock()
	delete(s.open, name)
	s.mu.Unlock()
}

// projectMayUse reports whether a store is open to a project.
func projectMayUse(store *vestav1alpha1.VestaSecretStore, project string) bool {
	return project != "" && (store.Spec.AllProjects || slices.Contains(store.Spec.Projects, project))
}

// remotePath joins a store's prefix and a requested path. A path cannot climb out of the
// prefix, which is what keeps one project's secrets from another.
func remotePath(prefix, path, project, environment string) (string, error) {
	fill := strings.NewReplacer("{project}", project, "{environment}", environment)
	path = strings.Trim(fill.Replace(path), "/")
	if path == "" {
		return "", fmt.Errorf("no path to read was given")
	}
	full := path
	if prefix = strings.Trim(fill.Replace(prefix), "/"); prefix != "" {
		full = prefix + "/" + path
	}
	for _, part := range strings.Split(full, "/") {
		if part == "" || part == "." || part == ".." || strings.ContainsFunc(part, func(r rune) bool { return r < ' ' || r == 0x7f }) {
			return "", fmt.Errorf("%q is not a valid path", path)
		}
	}
	return full, nil
}

// pickKeys applies a key mapping. Without one every value is taken as it is.
func pickKeys(values map[string]string, keys []vestav1alpha1.ExternalKeyMapping, path string) (map[string]string, error) {
	if len(keys) == 0 {
		return values, nil
	}
	out := make(map[string]string, len(keys))
	var missing []string
	for _, k := range keys {
		v, ok := values[k.RemoteKey]
		if !ok {
			missing = append(missing, describeSecretKey(k.RemoteKey))
			continue
		}
		name := k.LocalKey
		if name == "" {
			name = k.RemoteKey
		}
		out[name] = v
	}
	if len(missing) > 0 {
		// Not a partial result: an app restarted without a value it had is worse off than
		// one still running with the previous value.
		return nil, fmt.Errorf("%q has no %s", path, strings.Join(missing, ", "))
	}
	return out, nil
}

// secretEnvironment works out which project environment a VestaSecret belongs to from where
// it is, not from what it says: spec.project is only text, and naming another project in it
// must not open that project's part of a store.
func (r *VestaSecretReconciler) secretEnvironment(ctx context.Context, vs *vestav1alpha1.VestaSecret) (string, error) {
	env, ok := strings.CutPrefix(vs.Namespace, vs.Spec.Project+"-")
	if vs.Spec.Project == "" || !ok || env == "" {
		return "", fmt.Errorf("this secret is not in an environment of project %q", vs.Spec.Project)
	}
	var ns corev1.Namespace
	if err := r.Get(ctx, client.ObjectKey{Name: vs.Namespace}, &ns); err != nil {
		return "", err
	}
	if owner := ns.Labels["kubernetes.getvesta.sh/project"]; owner != "" && owner != vs.Spec.Project {
		return "", fmt.Errorf("this secret is not in an environment of project %q", vs.Spec.Project)
	}
	return env, nil
}

func (r *VestaSecretReconciler) fetchExternal(ctx context.Context, vs *vestav1alpha1.VestaSecret, store *vestav1alpha1.VestaSecretStore) (map[string]string, error) {
	ref := vs.Spec.ExternalSecret
	if vs.Spec.Type != "Opaque" {
		return nil, fmt.Errorf("only ordinary secrets can come from a secret store, not %s", vs.Spec.Type)
	}
	if store == nil {
		return nil, fmt.Errorf("there is no secret store called %q", ref.Store)
	}
	env, err := r.secretEnvironment(ctx, vs)
	if err != nil {
		return nil, err
	}
	if !projectMayUse(store, vs.Spec.Project) {
		return nil, fmt.Errorf("project %q may not use the secret store %q", vs.Spec.Project, store.Name)
	}
	path, err := remotePath(store.Spec.PathPrefix, ref.Path, vs.Spec.Project, env)
	if err != nil {
		return nil, err
	}
	c, err := r.Stores.connect(ctx, store)
	if err != nil {
		return nil, err
	}
	values, err := c.Read(ctx, path)
	if err != nil {
		return nil, err
	}
	return pickKeys(values, ref.Keys, path)
}

func storeRefresh(store *vestav1alpha1.VestaSecretStore) time.Duration {
	if store == nil || store.Spec.RefreshSeconds == 0 {
		return defaultStoreRefresh
	}
	return max(time.Duration(store.Spec.RefreshSeconds)*time.Second, minStoreRefresh)
}

// externalWait is how long until a secret has to be read again; zero means now.
//
// Writing the status wakes the controller again, so without this every read would lead
// straight to the next one.
func externalWait(vs *vestav1alpha1.VestaSecret, refresh time.Duration, now time.Time) time.Duration {
	last, err := time.Parse(time.RFC3339, vs.Status.LastAttemptAt)
	if err != nil || vs.Status.ObservedGeneration != vs.Generation ||
		vs.Status.SyncRequest != vs.Annotations[syncRequestAnnotation] {
		return 0
	}
	every := refresh
	if !vs.Status.Synced {
		every = min(refresh, externalRetry)
	}
	// A last attempt in the future means a clock was changed; waiting for it could take
	// arbitrarily long.
	return max(0, min(last.Add(every).Sub(now), every))
}

func (r *VestaSecretReconciler) reconcileExternal(ctx context.Context, vs *vestav1alpha1.VestaSecret) (ctrl.Result, error) {
	var store *vestav1alpha1.VestaSecretStore
	var found vestav1alpha1.VestaSecretStore
	err := r.Get(ctx, client.ObjectKey{Namespace: secretStoreNamespace, Name: vs.Spec.ExternalSecret.Store}, &found)
	switch {
	case err == nil:
		store = &found
	case !apierrors.IsNotFound(err):
		return ctrl.Result{}, err
	}

	var current corev1.Secret
	err = r.Get(ctx, client.ObjectKeyFromObject(vs), &current)
	if err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	exists := err == nil

	refresh := storeRefresh(store)
	// A Secret somebody deleted is put back at once, unless the last read failed: then
	// there is nothing to put back, and trying on every event would hammer the store.
	if wait := externalWait(vs, refresh, time.Now()); wait > 0 && (exists || !vs.Status.Synced) {
		return ctrl.Result{RequeueAfter: wait}, nil
	}

	values, fetchErr := r.fetchExternal(ctx, vs, store)
	data := map[string][]byte{}
	var invalid []string
	if fetchErr == nil {
		for k, v := range values {
			if validSecretKey(k) {
				data[k] = []byte(v)
			} else {
				invalid = append(invalid, describeSecretKey(k))
			}
		}
		if len(data) == 0 {
			fetchErr = fmt.Errorf("none of the names in the store can be used: %s", strings.Join(invalid, ", "))
		}
	}
	if fetchErr == nil {
		fetchErr = r.writeExternal(ctx, vs, data)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	vs.Status.LastAttemptAt = now
	vs.Status.ObservedGeneration = vs.Generation
	vs.Status.SyncRequest = vs.Annotations[syncRequestAnnotation]
	vs.Status.Synced = fetchErr == nil
	next := refresh
	if fetchErr != nil {
		log.FromContext(ctx).Info("could not sync a secret from its store; the values already in use are kept",
			"name", vs.Name, "namespace", vs.Namespace, "reason", fetchErr.Error())
		vs.Status.Message = fetchErr.Error()
		next = min(refresh, externalRetry)
	} else {
		sort.Strings(invalid)
		vs.Status.Message = ""
		vs.Status.InvalidKeys = invalid
		vs.Status.LastSyncedAt = now
		vs.Status.SecretName = vs.Name
		vs.Status.Keys = make([]string, 0, len(data))
		for k := range data {
			vs.Status.Keys = append(vs.Status.Keys, k)
		}
		sort.Strings(vs.Status.Keys)
	}
	if err := r.Status().Update(ctx, vs); err != nil {
		return statusConflict(err)
	}
	return ctrl.Result{RequeueAfter: next}, nil
}

// statusConflict treats a conflict as ordinary: writing the generated Secret, or a request to
// sync, wakes the controller before its cache has caught up. The next pass sees both.
func statusConflict(err error) (ctrl.Result, error) {
	if apierrors.IsConflict(err) {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	return ctrl.Result{}, err
}

// writeExternal stores the values. An unchanged Secret is not written: apps restart when its
// version changes, so writing one on every refresh would restart them every few minutes.
func (r *VestaSecretReconciler) writeExternal(ctx context.Context, vs *vestav1alpha1.VestaSecret, data map[string][]byte) error {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: vs.Name, Namespace: vs.Namespace}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, secret, func() error {
		secret.Labels = map[string]string{
			"app.kubernetes.io/managed-by":       "vesta-operator",
			"kubernetes.getvesta.sh/project":     vs.Spec.Project,
			"kubernetes.getvesta.sh/app":         vs.Spec.App,
			"kubernetes.getvesta.sh/environment": vs.Spec.Environment,
		}
		secret.Type = corev1.SecretTypeOpaque
		secret.Data = data
		return controllerutil.SetControllerReference(vs, secret, r.Scheme)
	})
	return err
}

// VestaSecretStoreReconciler reports whether each store can be reached and signed in to.
type VestaSecretStoreReconciler struct {
	client.Client
	Stores *SecretStores
}

// +kubebuilder:rbac:groups=kubernetes.getvesta.sh,resources=vestasecretstores,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=kubernetes.getvesta.sh,resources=vestasecretstores/status,verbs=get;update;patch

func (r *VestaSecretStoreReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var store vestav1alpha1.VestaSecretStore
	if err := r.Get(ctx, req.NamespacedName, &store); err != nil {
		if apierrors.IsNotFound(err) {
			r.Stores.forget(req.Name)
		}
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if store.Namespace != secretStoreNamespace {
		// Nothing reads it there, and it must not evict the real store's sign-in.
		return ctrl.Result{}, nil
	}

	var expires time.Time
	c, err := r.Stores.connect(ctx, &store)
	if err == nil {
		expires, err = c.Check(ctx)
	}

	store.Status.Ready = err == nil
	store.Status.Message = ""
	if err != nil {
		store.Status.Message = err.Error()
	}
	store.Status.CheckedAt = time.Now().UTC().Format(time.RFC3339)
	store.Status.TokenExpiresAt = ""
	if !expires.IsZero() {
		store.Status.TokenExpiresAt = expires.UTC().Format(time.RFC3339)
	}
	store.Status.ObservedGeneration = store.Generation
	store.Status.SyncRequest = store.Annotations[syncRequestAnnotation]
	if err := r.Status().Update(ctx, &store); err != nil {
		return statusConflict(err)
	}
	wait := storeCheckInterval
	if err != nil {
		wait = externalRetry
	} else if !expires.IsZero() {
		// A short-lived token has to be renewed before it runs out, not at the next
		// ordinary check.
		wait = max(10*time.Second, min(wait, time.Until(expires)/3))
	}
	return ctrl.Result{RequeueAfter: wait}, nil
}

func (r *VestaSecretStoreReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		// The status this writes must not start another check.
		For(&vestav1alpha1.VestaSecretStore{}, builder.WithPredicates(
			predicate.Or(predicate.GenerationChangedPredicate{}, predicate.AnnotationChangedPredicate{}))).
		Complete(r)
}
