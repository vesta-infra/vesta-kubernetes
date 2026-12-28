package controllers

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"kubernetes.getvesta.sh/operator/activator"
	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

type VestaAppReconciler struct {
	// ActivatorImage is the image the per-namespace wake-on-traffic proxy runs. Empty
	// disables the feature: nothing is created, and a sleeping app simply stays down.
	ActivatorImage         string
	ActivatorNamespaceRole string
	ActivatorWakeRole      string

	client.Client
	Scheme         *runtime.Scheme
	ConfigResolver *ConfigResolver
}

// targetEnv holds the resolved namespace and per-environment configuration
type targetEnv struct {
	Namespace string
	Config    vestav1alpha1.AppEnvironmentConfig
}

// +kubebuilder:rbac:groups=kubernetes.getvesta.sh,resources=vestaapps,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=kubernetes.getvesta.sh,resources=vestaapps/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kubernetes.getvesta.sh,resources=vestaapps/finalizers,verbs=update
// +kubebuilder:rbac:groups=kubernetes.getvesta.sh,resources=vestaenvironments,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=networking.k8s.io,resources=ingresses,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=networking.k8s.io,resources=ingressclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=autoscaling,resources=horizontalpodautoscalers,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=serviceaccounts,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=batch,resources=cronjobs;jobs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch;create

const vestaAppFinalizer = "kubernetes.getvesta.sh/app-cleanup"

func (r *VestaAppReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	// Refresh global config on each reconcile so we pick up VestaConfig changes
	if err := r.ConfigResolver.Refresh(ctx); err != nil {
		logger.Error(err, "failed to refresh VestaConfig")
	}

	var app vestav1alpha1.VestaApp
	if err := r.Get(ctx, req.NamespacedName, &app); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// Handle deletion: clean up resources in target namespaces
	if !app.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(&app, vestaAppFinalizer) {
			if err := r.cleanupApp(ctx, &app); err != nil {
				logger.Error(err, "failed to clean up app resources")
				return ctrl.Result{}, err
			}
			controllerutil.RemoveFinalizer(&app, vestaAppFinalizer)
			if err := r.Update(ctx, &app); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	// Add finalizer if not present
	needsUpdate := false
	if !controllerutil.ContainsFinalizer(&app, vestaAppFinalizer) {
		controllerutil.AddFinalizer(&app, vestaAppFinalizer)
		needsUpdate = true
	}

	logger.Info("reconciling VestaApp", "name", app.Name, "project", app.Spec.Project)

	if app.Labels == nil {
		app.Labels = map[string]string{}
	}
	if app.Labels["kubernetes.getvesta.sh/project"] != app.Spec.Project || app.Labels["kubernetes.getvesta.sh/app"] != app.Name {
		app.Labels["kubernetes.getvesta.sh/project"] = app.Spec.Project
		app.Labels["kubernetes.getvesta.sh/app"] = app.Name
		needsUpdate = true
	}
	if needsUpdate {
		if err := r.Update(ctx, &app); err != nil {
			return ctrl.Result{}, err
		}
		// Return early — the update triggers a re-queue with fresh resourceVersion
		return ctrl.Result{}, nil
	}

	for _, env := range app.Spec.Environments {
		if namespace := app.Spec.Project + "-" + env.Name; reservedNamespace(namespace) {
			return r.updateStatusFailed(ctx, &app, fmt.Errorf("environment %q would run in %s, which is reserved", env.Name, namespace))
		}
	}

	targetNamespaces, err := r.resolveTargetNamespaces(ctx, &app)
	if err != nil {
		return r.updateStatusFailed(ctx, &app, fmt.Errorf("resolve target namespaces: %w", err))
	}

	// Fetch project to get inherited labels/annotations
	var project vestav1alpha1.VestaProject
	projectLabels := map[string]string{}
	projectAnnotations := map[string]string{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: app.Namespace, Name: app.Spec.Project}, &project); err == nil {
		projectLabels = project.Spec.Labels
		projectAnnotations = project.Spec.Annotations
	}

	if len(targetNamespaces) == 0 {
		logger.Info("no target namespaces resolved, skipping resource reconciliation")
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	for _, target := range targetNamespaces {
		if err := r.ensureNamespace(ctx, target.Namespace); err != nil {
			return r.updateStatusFailed(ctx, &app, err)
		}

		if err := r.reconcileServiceAccount(ctx, &app, target); err != nil {
			return r.updateStatusFailed(ctx, &app, err)
		}

		if err := r.reconcilePVCs(ctx, &app, target.Namespace); err != nil {
			return r.updateStatusFailed(ctx, &app, err)
		}

		if err := r.reconcileDeployment(ctx, &app, target, projectLabels, projectAnnotations); err != nil {
			return r.updateStatusFailed(ctx, &app, err)
		}

		if err := r.reconcileService(ctx, &app, target); err != nil {
			return r.updateStatusFailed(ctx, &app, err)
		}

		if app.Spec.Ingress != nil || target.Config.Ingress != nil {
			// Before the Ingress, not after: the Ingress annotation names this middleware,
			// and Traefik drops an entire router whose middleware is missing. Creating it
			// second leaves a window -- and, when creation fails, a permanent dangling
			// reference that takes the route down rather than degrading it.
			if err := r.reconcileHTTPSRedirectMiddleware(ctx, &app, target); err != nil {
				return r.updateStatusFailed(ctx, &app, err)
			}
			if err := r.reconcileRateLimitMiddlewares(ctx, &app, target); err != nil {
				return r.updateStatusFailed(ctx, &app, err)
			}
			if err := r.reconcileIngress(ctx, &app, target); err != nil {
				return r.updateStatusFailed(ctx, &app, err)
			}
		} else {
			// Clean up orphaned Ingress if ingress config was removed
			if err := r.deleteAppIngress(ctx, &app, target); err != nil {
				logger.Error(err, "failed to delete orphaned ingress", "namespace", target.Namespace)
			}
		}

		r.deleteUnusedRateLimitMiddlewares(ctx, &app, target)

		// Reconcile redirect ingress (handles both creation and cleanup)
		if err := r.reconcileRedirectIngress(ctx, &app, target); err != nil {
			return r.updateStatusFailed(ctx, &app, err)
		}

		// The wake-on-traffic proxy, before the ingress that may point at it. Creating it
		// after would leave a window where the ingress names a Service that does not exist
		// yet -- which an ingress controller answers with a 503 for the whole router.
		if err := r.reconcileActivator(ctx, &app, target); err != nil {
			return r.updateStatusFailed(ctx, &app, err)
		}

		if target.Config.Autoscale != nil && target.Config.Autoscale.Enabled {
			if err := r.reconcileHPA(ctx, &app, target); err != nil {
				return r.updateStatusFailed(ctx, &app, err)
			}
		}

		// Always run: with no cronjobs in the spec this prunes any left behind
		// by a previous revision.
		if err := r.reconcileCronJobs(ctx, &app, target, projectLabels, projectAnnotations); err != nil {
			return r.updateStatusFailed(ctx, &app, err)
		}
	}

	if err := r.updateStatus(ctx, req.NamespacedName); err != nil {
		return ctrl.Result{}, err
	}

	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

// resolveTargetNamespaces determines which {project}-{env} namespaces to deploy
// into. If spec.environments is set, only those environments are targeted.
// Otherwise all environments for the project are used with default config.
//
// Reserved namespaces are left out, for cleanup as much as for deploying.
func (r *VestaAppReconciler) resolveTargetNamespaces(ctx context.Context, app *vestav1alpha1.VestaApp) ([]targetEnv, error) {
	if len(app.Spec.Environments) > 0 {
		targets := make([]targetEnv, 0, len(app.Spec.Environments))
		for _, env := range app.Spec.Environments {
			namespace := fmt.Sprintf("%s-%s", app.Spec.Project, env.Name)
			if reservedNamespace(namespace) {
				continue
			}
			targets = append(targets, targetEnv{Namespace: namespace, Config: env})
		}
		return targets, nil
	}

	var envList vestav1alpha1.VestaEnvironmentList
	if err := r.List(ctx, &envList, client.MatchingLabels{
		"kubernetes.getvesta.sh/project": app.Spec.Project,
	}); err != nil {
		return nil, fmt.Errorf("list environments for project %s: %w", app.Spec.Project, err)
	}

	targets := make([]targetEnv, 0, len(envList.Items))
	for _, env := range envList.Items {
		namespace := fmt.Sprintf("%s-%s", app.Spec.Project, env.Name)
		if reservedNamespace(namespace) {
			continue
		}
		targets = append(targets, targetEnv{
			Namespace: namespace,
			Config:    vestav1alpha1.AppEnvironmentConfig{Name: env.Name},
		})
	}
	return targets, nil
}

func (r *VestaAppReconciler) cleanupApp(ctx context.Context, app *vestav1alpha1.VestaApp) error {
	logger := log.FromContext(ctx)
	logger.Info("cleaning up resources for deleted app", "name", app.Name, "project", app.Spec.Project)

	targets, err := r.resolveTargetNamespaces(ctx, app)
	if err != nil {
		return fmt.Errorf("resolve namespaces for cleanup: %w", err)
	}

	for _, target := range targets {
		// Delete ServiceAccount
		sa := &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{Name: app.Name, Namespace: target.Namespace},
		}
		if err := r.Delete(ctx, sa); err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("delete serviceaccount %s/%s: %w", target.Namespace, app.Name, err)
		}

		// Delete Deployment
		deploy := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: app.Name, Namespace: target.Namespace},
		}
		if err := r.Delete(ctx, deploy); err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("delete deployment %s/%s: %w", target.Namespace, app.Name, err)
		}

		// Delete Service
		svc := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: app.Name, Namespace: target.Namespace},
		}
		if err := r.Delete(ctx, svc); err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("delete service %s/%s: %w", target.Namespace, app.Name, err)
		}

		// Delete Ingress
		ing := &networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{Name: app.Name, Namespace: target.Namespace},
		}
		if err := r.Delete(ctx, ing); err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("delete ingress %s/%s: %w", target.Namespace, app.Name, err)
		}

		// Delete the HTTPS redirect Middleware. Without this, deleting an app left the
		// middleware behind in a namespace with nothing referencing it -- and, worse,
		// recreating an app of the same name adopted a stale object it never wrote.
		redirectMW := &unstructured.Unstructured{}
		redirectMW.SetGroupVersionKind(traefikMiddlewareGVK())
		redirectMW.SetName(fmt.Sprintf("%s-https-redirect", app.Name))
		redirectMW.SetNamespace(target.Namespace)
		if err := r.Delete(ctx, redirectMW); err != nil && !errors.IsNotFound(err) && !meta.IsNoMatchError(err) {
			logger.Error(err, "failed to delete HTTPS redirect middleware",
				"namespace", target.Namespace, "name", redirectMW.GetName())
		}

		r.deleteRateLimitMiddlewares(ctx, app.Name, target.Namespace, nil)

		// Delete HPA
		hpa := &autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Name: app.Name, Namespace: target.Namespace},
		}
		if err := r.Delete(ctx, hpa); err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("delete hpa %s/%s: %w", target.Namespace, app.Name, err)
		}

		// Delete CronJobs
		var cronJobs batchv1.CronJobList
		if err := r.List(ctx, &cronJobs, client.InNamespace(target.Namespace), client.MatchingLabels{
			"kubernetes.getvesta.sh/app": app.Name,
		}); err == nil {
			for i := range cronJobs.Items {
				if err := r.Delete(ctx, &cronJobs.Items[i]); err != nil && !errors.IsNotFound(err) {
					return fmt.Errorf("delete cronjob %s/%s: %w", target.Namespace, cronJobs.Items[i].Name, err)
				}
			}
		}

		logger.Info("cleaned up resources", "namespace", target.Namespace, "app", app.Name)
	}

	return nil
}

func (r *VestaAppReconciler) ensureNamespace(ctx context.Context, name string) error {
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
	}
	if err := r.Create(ctx, ns); err != nil {
		if !errors.IsAlreadyExists(err) {
			return fmt.Errorf("create namespace %s: %w", name, err)
		}
	}
	return nil
}

// copyPullSecrets copies referenced registry secrets from vesta-system to the target
// namespace, leaving out any the project may not use.
func (r *VestaAppReconciler) copyPullSecrets(ctx context.Context, refs []corev1.LocalObjectReference, project, targetNS string) error {
	for _, ref := range refs {
		// Get the source secret from vesta-system
		src := &corev1.Secret{}
		if err := r.Get(ctx, client.ObjectKey{Namespace: "vesta-system", Name: ref.Name}, src); err != nil {
			if errors.IsNotFound(err) {
				continue // secret doesn't exist in vesta-system, may already be in target ns
			}
			return fmt.Errorf("get pull secret %s: %w", ref.Name, err)
		}

		refusal, err := r.pullSecretRefusal(ctx, src, project)
		if err != nil {
			return err
		}
		if refusal != "" {
			log.FromContext(ctx).Info("pull secret not copied", "secret", ref.Name, "project", project,
				"namespace", targetNS, "reason", refusal)
			if err := r.withdrawPullSecret(ctx, ref.Name, targetNS); err != nil {
				return fmt.Errorf("withdraw pull secret %s from %s: %w", ref.Name, targetNS, err)
			}
			continue
		}

		// Create or update in target namespace
		dst := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      ref.Name,
				Namespace: targetNS,
			},
		}
		_, err = controllerutil.CreateOrUpdate(ctx, r.Client, dst, func() error {
			dst.Type = src.Type
			dst.Data = src.Data
			dst.Labels = map[string]string{
				"app.kubernetes.io/managed-by": "vesta-operator",
				"kubernetes.getvesta.sh/type":  registryCopyLabel,
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("copy pull secret %s to %s: %w", ref.Name, targetNS, err)
		}
	}
	return nil
}

// reconcileServiceAccount creates a ServiceAccount per app per namespace with
// imagePullSecrets attached. Some registries require secrets on the SA rather
// than (or in addition to) the pod spec.
func (r *VestaAppReconciler) reconcileServiceAccount(ctx context.Context, app *vestav1alpha1.VestaApp, target targetEnv) error {
	// Collect all pull secrets (same merge logic as buildPodSpec)
	var projectPullSecrets []corev1.LocalObjectReference
	var project vestav1alpha1.VestaProject
	if err := r.Get(ctx, client.ObjectKey{Namespace: app.Namespace, Name: app.Spec.Project}, &project); err == nil {
		projectPullSecrets = project.Spec.ImagePullSecrets
	}

	seen := map[string]bool{}
	var merged []corev1.LocalObjectReference
	addRef := func(refs []corev1.LocalObjectReference) {
		for _, ref := range refs {
			if !seen[ref.Name] {
				merged = append(merged, corev1.LocalObjectReference{Name: ref.Name})
				seen[ref.Name] = true
			}
		}
	}
	// Platform-wide first, then narrower. These were configurable in the chart and read by
	// nothing: GetGlobalImagePullSecrets had no callers, so a value set there was plumbed
	// end to end and silently ignored — which is worse than not offering it, because the
	// only symptom is ImagePullBackOff on an app whose registry was supposedly configured.
	if r.ConfigResolver != nil {
		addRef(r.ConfigResolver.GetGlobalImagePullSecrets())
	}
	addRef(projectPullSecrets)
	if app.Spec.Image != nil {
		addRef(app.Spec.Image.ImagePullSecrets)
	}
	addRef(target.Config.ImagePullSecrets)

	// Copy secrets to the target namespace first
	if err := r.copyPullSecrets(ctx, merged, app.Spec.Project, target.Namespace); err != nil {
		log.FromContext(ctx).Error(err, "failed to copy pull secrets for SA", "namespace", target.Namespace)
	}

	labels := r.labelsForApp(app)

	return retry.OnError(retry.DefaultRetry, isRetriable, func() error {
		sa := &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{
				Name:      app.Name,
				Namespace: target.Namespace,
			},
		}

		_, err := controllerutil.CreateOrUpdate(ctx, r.Client, sa, func() error {
			sa.Labels = labels
			sa.ImagePullSecrets = merged
			return nil
		})
		if err != nil {
			return fmt.Errorf("reconcile serviceaccount %s/%s: %w", target.Namespace, app.Name, err)
		}

		log.FromContext(ctx).Info("serviceaccount reconciled", "namespace", target.Namespace, "pullSecrets", len(merged))
		return nil
	})
}

func (r *VestaAppReconciler) reconcileDeployment(ctx context.Context, app *vestav1alpha1.VestaApp, target targetEnv, projectLabels, projectAnnotations map[string]string) error {
	labels := r.labelsForApp(app)

	// When autoscaling is enabled, don't override replicas — let the HPA control them,
	// except while the app is at rest, where zero has to win over the autoscaler.
	autoscalingEnabled := target.Config.Autoscale != nil && target.Config.Autoscale.Enabled

	replicas, writeReplicas := resolveReplicas(app.Spec.DesiredState, target.Config.Replicas, autoscalingEnabled)

	// Fetch project for imagePullSecrets and its security profile. Going on after a failed
	// read would restart the pods under the platform's profile instead.
	var project vestav1alpha1.VestaProject
	if err := r.Get(ctx, client.ObjectKey{Namespace: app.Namespace, Name: app.Spec.Project}, &project); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("reading project %s: %w", app.Spec.Project, err)
	}
	projectPullSecrets := project.Spec.ImagePullSecrets

	container := r.buildContainer(app, target.Config.Resources, target.Config.Name, target.Config.Image)

	// configFingerprint accumulates ResourceVersions of secrets/configmaps that
	// feed env vars into the pod via envFrom. Including these in the rollout
	// hash forces a new ReplicaSet whenever any referenced data changes.
	var configFingerprintParts []string

	// Auto-inject the per-app secret ("{appName}-secrets") as envFrom if it exists in the target namespace.
	// This secret is created by the API when users add per-environment secrets.
	appSecretName := app.Name + "-secrets"
	appSecrets := &corev1.Secret{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: target.Namespace, Name: appSecretName}, appSecrets); err == nil {
		configFingerprintParts = append(configFingerprintParts, fmt.Sprintf("secret/%s=%s", appSecretName, appSecrets.ResourceVersion))
		// Check it's not already referenced via explicit spec.runtime.secrets
		alreadyBound := false
		for _, sb := range app.Spec.Runtime.Secrets {
			if sb.SecretRef != nil && sb.SecretRef.Name == appSecretName {
				alreadyBound = true
				break
			}
		}
		if !alreadyBound {
			container.EnvFrom = append(container.EnvFrom, corev1.EnvFromSource{
				SecretRef: &corev1.SecretEnvSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: appSecretName},
				},
			})
		}
	}

	// Track ResourceVersions of any explicitly-bound secrets so updates to those
	// also trigger rollouts.
	for _, sb := range app.Spec.Runtime.Secrets {
		if sb.SecretRef == nil || sb.SecretRef.Name == "" {
			continue
		}
		boundSecret := &corev1.Secret{}
		if err := r.Get(ctx, client.ObjectKey{Namespace: target.Namespace, Name: sb.SecretRef.Name}, boundSecret); err == nil {
			configFingerprintParts = append(configFingerprintParts, fmt.Sprintf("secret/%s=%s", sb.SecretRef.Name, boundSecret.ResourceVersion))
		}
	}

	// Auto-inject the per-app ConfigMap ("{appName}-envvars") as envFrom if it exists.
	// This ConfigMap is created by the API when users add per-environment env vars.
	appEnvVarsCM := app.Name + "-envvars"
	cm := &corev1.ConfigMap{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: target.Namespace, Name: appEnvVarsCM}, cm); err == nil {
		configFingerprintParts = append(configFingerprintParts, fmt.Sprintf("configmap/%s=%s", appEnvVarsCM, cm.ResourceVersion))
		container.EnvFrom = append(container.EnvFrom, corev1.EnvFromSource{
			ConfigMapRef: &corev1.ConfigMapEnvSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: appEnvVarsCM},
			},
		})
	}

	podSpec := r.buildPodSpec(app, container, projectPullSecrets, target.Config.ImagePullSecrets, project.Spec.SecurityProfile)

	// Set the per-app ServiceAccount (which has imagePullSecrets attached)
	podSpec.ServiceAccountName = app.Name

	var op controllerutil.OperationResult
	err := retry.OnError(retry.DefaultRetry, isRetriable, func() error {
		deploy := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      app.Name,
				Namespace: target.Namespace,
			},
		}

		var createErr error
		op, createErr = controllerutil.CreateOrUpdate(ctx, r.Client, deploy, func() error {
			deploy.Labels = labels
			// Apply project-level labels first, then app-level overrides
			for k, v := range projectLabels {
				deploy.Labels[k] = v
			}
			if app.Spec.CustomConfig != nil {
				for k, v := range app.Spec.CustomConfig.Labels {
					deploy.Labels[k] = v
				}
			}
			deploy.Annotations = map[string]string{}
			// Apply project-level annotations first, then app-level overrides
			for k, v := range projectAnnotations {
				deploy.Annotations[k] = v
			}
			if app.Spec.CustomConfig != nil {
				for k, v := range app.Spec.CustomConfig.Annotations {
					deploy.Annotations[k] = v
				}
			}

			deploy.Spec.Selector = &metav1.LabelSelector{
				MatchLabels: labels,
			}

			// Compute a hash of the pod spec + the data-fingerprint of envFrom
			// sources (Secret/ConfigMap ResourceVersions) so that any change
			// — pod size, env vars, image, volumes, OR the contents of a
			// referenced Secret/ConfigMap — forces a rolling update.
			specHash := computeRolloutHash(podSpec, configFingerprintParts)

			// Preserve a manually-applied restart annotation (set by the API's
			// RestartApp / restartDeployment helpers). Without this, the next
			// reconcile would overwrite the pod template annotations and cancel
			// the rollout the user just requested.
			tplAnnotations := map[string]string{
				"kubernetes.getvesta.sh/spec-hash": specHash,
			}
			if existing := deploy.Spec.Template.Annotations["kubernetes.getvesta.sh/restartedAt"]; existing != "" {
				tplAnnotations["kubernetes.getvesta.sh/restartedAt"] = existing
			}

			deploy.Spec.Template = corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      labels,
					Annotations: tplAnnotations,
				},
				Spec: podSpec,
			}

			setRolloutStrategy(&deploy.Spec, podSpec)

			// resolveReplicas has already decided this: it says no when an HPA owns the
			// field, and yes regardless while the app is at rest, where zero must win
			// over the autoscaler.
			if writeReplicas {
				deploy.Spec.Replicas = &replicas
			} else if deploy.Spec.Replicas != nil && *deploy.Spec.Replicas == 0 {
				// Woken or started. Kubernetes turns an autoscaler off while its target is
				// at zero, so nothing else would ever bring the app back.
				floor := autoscaleFloor(target.Config.Autoscale)
				deploy.Spec.Replicas = &floor
			}

			return nil
		})
		return createErr
	})

	if err != nil {
		return fmt.Errorf("reconcile deployment in %s: %w", target.Namespace, err)
	}

	log.FromContext(ctx).Info("deployment reconciled", "namespace", target.Namespace, "operation", op)
	return nil
}

// resolveImage returns the image an environment runs, applying the per-environment
// override on top of the app-level image. This is the single source of truth for
// "what is deployed where" — status reporting must use it rather than reading
// spec.image directly, which is only the default for environments without a tag.
func resolveImage(app *vestav1alpha1.VestaApp, envImage *vestav1alpha1.ImageConfig) string {
	// Per-environment image override takes precedence over app-level image
	if envImage != nil && envImage.Repository != "" {
		tag := "latest"
		if envImage.Tag != "" {
			tag = envImage.Tag
		}
		return fmt.Sprintf("%s:%s", envImage.Repository, tag)
	}
	if envImage != nil && envImage.Tag != "" && app.Spec.Image != nil {
		// Environment overrides only the tag, keep the app-level repository
		return fmt.Sprintf("%s:%s", app.Spec.Image.Repository, envImage.Tag)
	}
	if app.Spec.Image != nil {
		tag := "latest"
		if app.Spec.Image.Tag != "" {
			tag = app.Spec.Image.Tag
		}
		return fmt.Sprintf("%s:%s", app.Spec.Image.Repository, tag)
	}
	return "placeholder:latest"
}

// Kubernetes requires port names to be unique within a container and within a
// Service, at most 15 characters, lowercase alphanumeric or '-', and to contain
// at least one letter. A spec that violates this is rejected on every reconcile,
// so the app can never converge -- the helpers below repair what they can instead
// of letting one bad field wedge the whole object. The API rejects these specs at
// the door; this is for specs already stored from before that check existed.

var portNameInvalidChars = regexp.MustCompile(`[^a-z0-9-]`)

// sanitizePortName coerces a name into a legal port name, falling back to one
// derived from the port number when nothing usable is left.
func sanitizePortName(name string, port int32) string {
	n := portNameInvalidChars.ReplaceAllString(strings.ToLower(name), "-")
	n = strings.Trim(n, "-")
	if len(n) > 15 {
		n = strings.Trim(n[:15], "-")
	}
	// Must contain at least one letter, so a purely numeric name is not legal.
	if n == "" || !strings.ContainsAny(n, "abcdefghijklmnopqrstuvwxyz") {
		n = fmt.Sprintf("p-%d", port)
		if len(n) > 15 {
			n = n[:15]
		}
	}
	return n
}

// uniquePortName returns a legal name not already in used, suffixing -2, -3, ...
// until it finds one. The returned name is recorded in used.
func uniquePortName(name string, port int32, used map[string]bool) string {
	base := sanitizePortName(name, port)
	candidate := base
	for i := 2; used[candidate]; i++ {
		suffix := fmt.Sprintf("-%d", i)
		trimmed := base
		if len(trimmed)+len(suffix) > 15 {
			trimmed = strings.Trim(base[:15-len(suffix)], "-")
			if trimmed == "" {
				trimmed = "p"
			}
		}
		candidate = trimmed + suffix
	}
	used[candidate] = true
	return candidate
}

// buildContainerPorts maps service ports onto container ports, collapsing entries
// that resolve to the same container port and protocol (listing one twice adds
// nothing) and forcing names to be unique. Container port names are informational
// here -- probes and Service targets both address ports numerically -- so renaming
// a duplicate changes no behaviour.
func buildContainerPorts(ports []vestav1alpha1.ServicePort) []corev1.ContainerPort {
	var out []corev1.ContainerPort
	seen := map[string]bool{}
	usedNames := map[string]bool{}

	for _, p := range ports {
		protocol := corev1.ProtocolTCP
		if p.Protocol != "" {
			protocol = corev1.Protocol(p.Protocol)
		}
		targetPort := p.TargetPort
		if targetPort == 0 {
			targetPort = p.Port
		}
		if targetPort <= 0 {
			continue
		}

		key := fmt.Sprintf("%d/%s", targetPort, protocol)
		if seen[key] {
			continue
		}
		seen[key] = true

		out = append(out, corev1.ContainerPort{
			Name:          uniquePortName(p.Name, targetPort, usedNames),
			ContainerPort: targetPort,
			Protocol:      protocol,
		})
	}
	return out
}

// buildServicePorts maps spec ports onto Service ports, dropping entries that
// repeat a port/protocol pair (a Service cannot expose the same port twice) and
// forcing names to be unique.
func buildServicePorts(ports []vestav1alpha1.ServicePort) []corev1.ServicePort {
	var out []corev1.ServicePort
	seen := map[string]bool{}
	usedNames := map[string]bool{}

	for _, p := range ports {
		if p.Port <= 0 {
			continue
		}
		protocol := corev1.ProtocolTCP
		if p.Protocol != "" {
			protocol = corev1.Protocol(p.Protocol)
		}

		key := fmt.Sprintf("%d/%s", p.Port, protocol)
		if seen[key] {
			continue
		}
		seen[key] = true

		targetPort := p.TargetPort
		if targetPort == 0 {
			targetPort = p.Port
		}

		sp := corev1.ServicePort{
			Name:       uniquePortName(p.Name, p.Port, usedNames),
			Port:       p.Port,
			TargetPort: intstr.FromInt32(targetPort),
			Protocol:   protocol,
		}
		if p.NodePort > 0 {
			sp.NodePort = p.NodePort
		}
		out = append(out, sp)
	}
	return out
}

func (r *VestaAppReconciler) buildContainer(app *vestav1alpha1.VestaApp, envResources *vestav1alpha1.ResourceConfig, envName string, envImage *vestav1alpha1.ImageConfig) corev1.Container {
	image := resolveImage(app, envImage)

	container := corev1.Container{
		Name:  "app",
		Image: image,
	}

	pullPolicy := corev1.PullPolicy("")
	if envImage != nil && envImage.PullPolicy != "" {
		pullPolicy = envImage.PullPolicy
	} else if app.Spec.Image != nil && app.Spec.Image.PullPolicy != "" {
		pullPolicy = app.Spec.Image.PullPolicy
	}
	if pullPolicy != "" {
		container.ImagePullPolicy = pullPolicy
	}

	if app.Spec.Service != nil && len(app.Spec.Service.Ports) > 0 {
		container.Ports = buildContainerPorts(app.Spec.Service.Ports)
	} else if app.Spec.Runtime.Port > 0 {
		container.Ports = []corev1.ContainerPort{
			{
				Name:          "http",
				ContainerPort: app.Spec.Runtime.Port,
				Protocol:      corev1.ProtocolTCP,
			},
		}
	}

	// Start command handling.
	//   - command + args  -> exec form: command becomes the container entrypoint
	//     (shell-split so multi-word commands like "npm start" work) and args are
	//     passed straight through, exactly like a Kubernetes command/args pair.
	//     This works on distroless/scratch images and preserves PID-1 signalling.
	//   - command only     -> convenience shell form: run as a "/bin/sh -c" one-liner.
	//   - args only        -> override the image CMD while keeping its ENTRYPOINT.
	if app.Spec.Runtime.Command != "" {
		if len(app.Spec.Runtime.Args) > 0 {
			container.Command = shellSplit(app.Spec.Runtime.Command)
			container.Args = app.Spec.Runtime.Args
		} else {
			container.Command = []string{"/bin/sh", "-c", app.Spec.Runtime.Command}
		}
	} else if len(app.Spec.Runtime.Args) > 0 {
		container.Args = app.Spec.Runtime.Args
	}

	container.Env = append(container.Env, app.Spec.Runtime.Env...)

	for _, sb := range app.Spec.Runtime.Secrets {
		// Skip if this binding is scoped to specific environments and the current one isn't in the list
		if len(sb.Environments) > 0 {
			match := false
			for _, e := range sb.Environments {
				if e == envName {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}

		if sb.SecretRef != nil {
			if len(sb.Keys) > 0 {
				for _, km := range sb.Keys {
					container.Env = append(container.Env, corev1.EnvVar{
						Name: km.EnvVar,
						ValueFrom: &corev1.EnvVarSource{
							SecretKeyRef: &corev1.SecretKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{Name: sb.SecretRef.Name},
								Key:                  km.SecretKey,
							},
						},
					})
				}
			} else {
				container.EnvFrom = append(container.EnvFrom, corev1.EnvFromSource{
					SecretRef: &corev1.SecretEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{Name: sb.SecretRef.Name},
					},
				})
			}
		}
		if sb.SecretKeyRef != nil {
			container.Env = append(container.Env, corev1.EnvVar{
				Name: sb.SecretKeyRef.EnvVar,
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: sb.SecretKeyRef.Name},
						Key:                  sb.SecretKeyRef.Key,
					},
				},
			})
		}
		if sb.SecretMount != nil {
			container.VolumeMounts = append(container.VolumeMounts, corev1.VolumeMount{
				Name:      fmt.Sprintf("secret-%s", sb.SecretMount.Name),
				MountPath: sb.SecretMount.MountPath,
				ReadOnly:  sb.SecretMount.ReadOnly,
			})
		}
	}

	for _, v := range app.Spec.Runtime.Volumes {
		container.VolumeMounts = append(container.VolumeMounts, corev1.VolumeMount{
			Name:      v.Name,
			MountPath: v.MountPath,
		})
	}

	// Resolve resources: per-env overrides app-level, size name resolves via ConfigResolver
	effectiveResources := app.Spec.Resources
	if envResources != nil {
		effectiveResources = envResources
	}

	if effectiveResources != nil {
		if effectiveResources.Size != "" && r.ConfigResolver != nil {
			reqs, lims := r.ConfigResolver.ResolvePodSize(effectiveResources.Size)
			container.Resources.Requests = reqs
			container.Resources.Limits = lims
		} else {
			if effectiveResources.Requests != nil {
				container.Resources.Requests = effectiveResources.Requests
			}
			if effectiveResources.Limits != nil {
				container.Resources.Limits = effectiveResources.Limits
			}
		}
	}

	// Set default resource requests so HPA can calculate utilization percentages
	if container.Resources.Requests == nil {
		container.Resources.Requests = corev1.ResourceList{}
	}
	if _, ok := container.Resources.Requests[corev1.ResourceCPU]; !ok {
		container.Resources.Requests[corev1.ResourceCPU] = resource.MustParse("100m")
	}
	if _, ok := container.Resources.Requests[corev1.ResourceMemory]; !ok {
		container.Resources.Requests[corev1.ResourceMemory] = resource.MustParse("128Mi")
	}

	// Health checks (liveness + readiness probes)
	if hc := app.Spec.HealthCheck; hc != nil {
		if probe := r.buildProbe(hc, app.Spec.Runtime.Port); probe != nil {
			container.LivenessProbe = probe.DeepCopy()
			container.ReadinessProbe = probe.DeepCopy()
		}
	}

	return container
}

func (r *VestaAppReconciler) buildProbe(hc *vestav1alpha1.HealthCheckConfig, runtimePort int32) *corev1.Probe {
	probe := &corev1.Probe{}

	switch hc.Type {
	case "http":
		port := hc.Port
		if port == 0 {
			port = runtimePort
		}
		if port == 0 {
			return nil
		}
		path := hc.Path
		if path == "" {
			path = "/"
		}
		probe.ProbeHandler = corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: path,
				Port: intstr.FromInt32(port),
			},
		}
	case "tcp":
		port := hc.Port
		if port == 0 {
			port = runtimePort
		}
		if port == 0 {
			return nil
		}
		probe.ProbeHandler = corev1.ProbeHandler{
			TCPSocket: &corev1.TCPSocketAction{
				Port: intstr.FromInt32(port),
			},
		}
	case "exec":
		if hc.Command != "" {
			probe.ProbeHandler = corev1.ProbeHandler{
				Exec: &corev1.ExecAction{
					Command: []string{"/bin/sh", "-c", hc.Command},
				},
			}
		}
	}

	if hc.InitialDelaySeconds > 0 {
		probe.InitialDelaySeconds = hc.InitialDelaySeconds
	}
	if hc.PeriodSeconds > 0 {
		probe.PeriodSeconds = hc.PeriodSeconds
	} else {
		probe.PeriodSeconds = 10
	}
	if hc.TimeoutSeconds > 0 {
		probe.TimeoutSeconds = hc.TimeoutSeconds
	}
	if hc.FailureThreshold > 0 {
		probe.FailureThreshold = hc.FailureThreshold
	}
	if hc.SuccessThreshold > 0 {
		probe.SuccessThreshold = hc.SuccessThreshold
	}

	return probe
}

func (r *VestaAppReconciler) buildPodSpec(app *vestav1alpha1.VestaApp, container corev1.Container, projectPullSecrets, envPullSecrets []corev1.LocalObjectReference, projectProfile string) corev1.PodSpec {
	podSpec := corev1.PodSpec{
		Containers: []corev1.Container{container},
	}

	// Merge imagePullSecrets: project-level, then app-level, then env-level overrides
	seen := map[string]bool{}
	addPullSecret := func(refs []corev1.LocalObjectReference) {
		for _, ref := range refs {
			if !seen[ref.Name] {
				podSpec.ImagePullSecrets = append(podSpec.ImagePullSecrets, corev1.LocalObjectReference{Name: ref.Name})
				seen[ref.Name] = true
			}
		}
	}
	// Same order as the ServiceAccount above: platform, project, app, environment.
	if r.ConfigResolver != nil {
		addPullSecret(r.ConfigResolver.GetGlobalImagePullSecrets())
	}
	addPullSecret(projectPullSecrets)
	if app.Spec.Image != nil {
		addPullSecret(app.Spec.Image.ImagePullSecrets)
	}
	addPullSecret(envPullSecrets)

	for _, sb := range app.Spec.Runtime.Secrets {
		if sb.SecretMount != nil {
			podSpec.Volumes = append(podSpec.Volumes, corev1.Volume{
				Name: fmt.Sprintf("secret-%s", sb.SecretMount.Name),
				VolumeSource: corev1.VolumeSource{
					Secret: &corev1.SecretVolumeSource{
						SecretName: sb.SecretMount.Name,
					},
				},
			})
		}
	}

	for _, v := range app.Spec.Runtime.Volumes {
		if v.PersistentVolumeClaim != nil {
			podSpec.Volumes = append(podSpec.Volumes, corev1.Volume{
				Name: v.Name,
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
						ClaimName: v.PersistentVolumeClaim.ClaimName,
					},
				},
			})
		}
	}

	// Hardening last, so it can see the app's own ports and mounts. Does nothing at all
	// under the default profile, which is what every existing app resolves to.
	ApplySecurityProfile(&podSpec, r.securityProfileFor(app, projectProfile))

	return podSpec
}

// securityProfileFor resolves the hardening profile for one app.
func (r *VestaAppReconciler) securityProfileFor(app *vestav1alpha1.VestaApp, project string) string {
	var platform string
	if cfg := r.ConfigResolver.GetConfig(); cfg != nil && cfg.Security != nil {
		platform = cfg.Security.Profile
	}
	return ResolveSecurityProfile(platform, project, app.Spec.SecurityProfile)
}

func (r *VestaAppReconciler) reconcilePVCs(ctx context.Context, app *vestav1alpha1.VestaApp, namespace string) error {
	logger := log.FromContext(ctx)
	for _, v := range app.Spec.Runtime.Volumes {
		if v.PersistentVolumeClaim == nil {
			continue
		}
		size := v.PersistentVolumeClaim.Size
		if size == "" {
			size = "1Gi"
		}
		pvc := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{
				Name:      v.PersistentVolumeClaim.ClaimName,
				Namespace: namespace,
				Labels: map[string]string{
					"app.kubernetes.io/managed-by":   "vesta",
					"kubernetes.getvesta.sh/app":     app.Name,
					"kubernetes.getvesta.sh/project": app.Spec.Project,
				},
			},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceStorage: resource.MustParse(size),
					},
				},
			},
		}
		existing := &corev1.PersistentVolumeClaim{}
		err := r.Get(ctx, client.ObjectKeyFromObject(pvc), existing)
		if errors.IsNotFound(err) {
			logger.Info("creating PVC", "name", pvc.Name, "namespace", namespace, "size", size)
			if err := r.Create(ctx, pvc); err != nil {
				return fmt.Errorf("create PVC %s: %w", pvc.Name, err)
			}
		} else if err != nil {
			return fmt.Errorf("get PVC %s: %w", pvc.Name, err)
		}
	}
	return nil
}

func (r *VestaAppReconciler) reconcileService(ctx context.Context, app *vestav1alpha1.VestaApp, target targetEnv) error {
	// Determine service config: per-environment override → app-level → legacy runtime.port
	svcCfg := app.Spec.Service
	if target.Config.Service != nil {
		// Merge: env overrides app-level service config
		merged := &vestav1alpha1.ServiceConfig{}
		if svcCfg != nil {
			merged.Type = svcCfg.Type
			merged.Ports = svcCfg.Ports
		}
		if target.Config.Service.Type != "" {
			merged.Type = target.Config.Service.Type
		}
		if len(target.Config.Service.Ports) > 0 {
			merged.Ports = target.Config.Service.Ports
		}
		svcCfg = merged
	}

	// Determine service ports: prefer spec.service.ports, fall back to runtime.port
	var svcPorts []corev1.ServicePort
	var svcType corev1.ServiceType

	if svcCfg != nil && len(svcCfg.Ports) > 0 {
		svcPorts = buildServicePorts(svcCfg.Ports)
		switch svcCfg.Type {
		case "NodePort":
			svcType = corev1.ServiceTypeNodePort
		case "LoadBalancer":
			svcType = corev1.ServiceTypeLoadBalancer
		default:
			svcType = corev1.ServiceTypeClusterIP
		}
	} else if app.Spec.Runtime.Port > 0 {
		// Legacy single-port mode
		svcPorts = []corev1.ServicePort{
			{
				Name:       "http",
				Port:       80,
				TargetPort: intstr.FromInt32(app.Spec.Runtime.Port),
				Protocol:   corev1.ProtocolTCP,
			},
		}
		svcType = corev1.ServiceTypeClusterIP
	} else {
		return nil
	}

	labels := r.labelsForApp(app)

	return retry.OnError(retry.DefaultRetry, isRetriable, func() error {
		svc := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      app.Name,
				Namespace: target.Namespace,
			},
		}

		_, err := controllerutil.CreateOrUpdate(ctx, r.Client, svc, func() error {
			svc.Labels = labels
			svc.Spec.Selector = labels
			svc.Spec.Ports = svcPorts
			svc.Spec.Type = svcType
			return nil
		})
		return err
	})
}

// defaultIngressClassAnnotation marks the cluster-wide default IngressClass.
const defaultIngressClassAnnotation = "ingressclass.kubernetes.io/is-default-class"

// resolveIngressClassName resolves which IngressClass an app's ingresses belong to:
// app-level override → platform default (VestaConfig) → the cluster's default IngressClass.
// The last fallback matters because controllers such as Traefik only load an ingress'
// TLS secret for ingresses they own — an unclassed ingress is served with the
// controller's default self-signed certificate instead. Returns "" if none is found.
func (r *VestaAppReconciler) resolveIngressClassName(ctx context.Context, app *vestav1alpha1.VestaApp) string {
	if app.Spec.Ingress != nil && app.Spec.Ingress.IngressClassName != "" {
		return app.Spec.Ingress.IngressClassName
	}
	if name := r.ConfigResolver.GetIngressClassName(); name != "" {
		return name
	}

	classes := &networkingv1.IngressClassList{}
	if err := r.Client.List(ctx, classes); err != nil {
		log.FromContext(ctx).V(1).Info("unable to list IngressClasses to resolve the default", "error", err.Error())
		return ""
	}
	for i := range classes.Items {
		if classes.Items[i].Annotations[defaultIngressClassAnnotation] == "true" {
			return classes.Items[i].Name
		}
	}
	return ""
}

// clusterIssuerAnnotation is the cert-manager annotation naming the issuer for an Ingress.
const clusterIssuerAnnotation = "cert-manager.io/cluster-issuer"

// TLS modes for IngressConfig.TLSMode / IngressOverride.TLSMode.
const (
	// tlsModeManual uses a certificate the user supplied via TLSSecretName.
	tlsModeManual = "manual"
	// tlsModeCustomAnnotations hands TLS entirely to the user's raw ingress annotations.
	tlsModeCustomAnnotations = "custom-annotations"
)

// certConfig is the resolved certificate strategy for one app-environment.
type certConfig struct {
	// ClusterIssuer is stamped as the cert-manager annotation. Empty when the certificate
	// is user-supplied, when the mode is Unmanaged, or when nothing is configured anywhere.
	ClusterIssuer string
	// SecretName is the Ingress' TLS secret — either a certificate the user supplied or
	// the generated "<app>-<env>-tls" that cert-manager writes into.
	SecretName string
	// Unmanaged means the user asked to drive TLS through raw ingress annotations. The
	// operator stamps neither the issuer annotation nor spec.tls and leaves their
	// annotations in sole charge.
	Unmanaged bool
	// AdoptedFromAnnotation records that the issuer came from a legacy
	// cert-manager.io/cluster-issuer annotation rather than a field, which is how installs
	// predating the provider selector keep working until the app is next saved.
	AdoptedFromAnnotation bool
}

// resolveCertConfig decides how one app-environment gets its certificate.
//
// Precedence, highest first:
//
//	env  tlsMode / app tlsMode == custom-annotations  → Unmanaged, stamp nothing
//	env  tlsSecretName → app tlsSecretName            → user-supplied cert, no issuer
//	env  clusterIssuer → app clusterIssuer            → the provider selector
//	env  annotations[cert-manager.io/cluster-issuer]  → legacy, adopted
//	app  annotations[cert-manager.io/cluster-issuer]  → legacy, adopted
//	VestaConfig.spec.clusterIssuer                    → the instance default
//
// The two legacy annotation tiers exist because before the provider selector shipped, a
// hand-written annotation was the *only* way to choose an issuer per environment, and it
// won by virtue of being merged after the operator's own annotations. Ranking it below the
// fields but above the instance default keeps every such install resolving to the same
// issuer, while letting an explicit selection win from now on.
func resolveCertConfig(app *vestav1alpha1.VestaApp, envIngress *vestav1alpha1.IngressOverride,
	globalIssuer, defaultSecretName string) certConfig {

	appIngress := app.Spec.Ingress

	mode := ""
	if appIngress != nil {
		mode = appIngress.TLSMode
	}
	if envIngress != nil && envIngress.TLSMode != "" {
		mode = envIngress.TLSMode
	}
	if mode == tlsModeCustomAnnotations {
		return certConfig{Unmanaged: true, SecretName: defaultSecretName}
	}

	// A user-supplied certificate settles it: there is nothing for cert-manager to issue.
	if envIngress != nil && envIngress.TLSSecretName != "" {
		return certConfig{SecretName: envIngress.TLSSecretName}
	}
	if appIngress != nil && appIngress.TLSSecretName != "" {
		return certConfig{SecretName: appIngress.TLSSecretName}
	}
	// Manual mode with no secret named yet — the user is mid-way through supplying one.
	// Stamp no issuer rather than silently falling back to ACME and issuing a certificate
	// they did not ask for.
	if mode == tlsModeManual {
		return certConfig{SecretName: defaultSecretName}
	}

	cfg := certConfig{SecretName: defaultSecretName}

	switch {
	case envIngress != nil && envIngress.ClusterIssuer != "":
		cfg.ClusterIssuer = envIngress.ClusterIssuer
	case appIngress != nil && appIngress.ClusterIssuer != "":
		cfg.ClusterIssuer = appIngress.ClusterIssuer
	default:
		// Legacy: an issuer typed into the raw annotation map.
		if envIngress != nil {
			if v := envIngress.Annotations[clusterIssuerAnnotation]; v != "" {
				cfg.ClusterIssuer, cfg.AdoptedFromAnnotation = v, true
			}
		}
		if cfg.ClusterIssuer == "" && appIngress != nil {
			if v := appIngress.Annotations[clusterIssuerAnnotation]; v != "" {
				cfg.ClusterIssuer, cfg.AdoptedFromAnnotation = v, true
			}
		}
		if cfg.ClusterIssuer == "" {
			cfg.ClusterIssuer = globalIssuer
		}
	}

	return cfg
}

// firstEnvironmentURL is the app's URL when it has no app-level domain: the first domain any
// environment serves, which is where it is actually reachable now that domains are set per
// environment.
func firstEnvironmentURL(app *vestav1alpha1.VestaApp) string {
	for _, env := range app.Spec.Environments {
		if env.Ingress == nil {
			continue
		}
		domain := env.Ingress.Domain
		if len(env.Ingress.Domains) > 0 {
			domain = env.Ingress.Domains[0]
		}
		if strings.TrimSpace(domain) == "" {
			continue
		}
		tls := app.Spec.Ingress != nil && app.Spec.Ingress.TLS
		if env.Ingress.TLS != nil {
			tls = *env.Ingress.TLS
		}
		scheme := "http"
		if tls {
			scheme = "https"
		}
		return fmt.Sprintf("%s://%s", scheme, domain)
	}
	return ""
}

// deleteAppIngress removes the app's Ingress in one environment, if there is one.
func (r *VestaAppReconciler) deleteAppIngress(ctx context.Context, app *vestav1alpha1.VestaApp, target targetEnv) error {
	ing := &networkingv1.Ingress{}
	if err := r.Client.Get(ctx, client.ObjectKey{Namespace: target.Namespace, Name: app.Name}, ing); err != nil {
		return client.IgnoreNotFound(err)
	}
	return client.IgnoreNotFound(r.Client.Delete(ctx, ing))
}

func (r *VestaAppReconciler) reconcileIngress(ctx context.Context, app *vestav1alpha1.VestaApp, target targetEnv) error {
	labels := r.labelsForApp(app)
	pathType := networkingv1.PathTypePrefix

	// Resolve per-environment domains: env override → domain template → app-level domain
	var domains []string
	if target.Config.Ingress != nil && len(target.Config.Ingress.Domains) > 0 {
		domains = target.Config.Ingress.Domains
	} else if target.Config.Ingress != nil && target.Config.Ingress.Domain != "" {
		domains = []string{target.Config.Ingress.Domain}
	} else if tpl := r.ConfigResolver.GetDomainTemplate(); tpl != "" && target.Config.Name != "" {
		expanded := strings.ReplaceAll(tpl, "{{app}}", app.Name)
		expanded = strings.ReplaceAll(expanded, "{{env}}", target.Config.Name)
		expanded = strings.ReplaceAll(expanded, "{{domain}}", r.ConfigResolver.GetDomain())
		domains = []string{expanded}
	} else if app.Spec.Ingress != nil && app.Spec.Ingress.Domain != "" {
		domains = []string{app.Spec.Ingress.Domain}
	} else {
		// No domains resolvable, so there must be no Ingress. Returning without deleting
		// one left it serving after its domain was removed: the app still had an ingress
		// block (a certificate issuer, say), so the orphan cleanup in Reconcile never ran.
		return r.deleteAppIngress(ctx, app, target)
	}

	// Filter out empty-string domains
	filtered := domains[:0]
	for _, d := range domains {
		if strings.TrimSpace(d) != "" {
			filtered = append(filtered, d)
		}
	}
	if len(filtered) == 0 {
		return r.deleteAppIngress(ctx, app, target)
	}
	domains = filtered

	// Each domain gets its own backend port: spec.ingress.domainPorts can send one domain
	// to a different Service port than the rest, which otherwise use the default port.
	domainPorts, err := resolveDomainPorts(app, target, domains)
	if err != nil {
		return err
	}

	// Resolve per-environment TLS: env override → app-level TLS → default false
	tlsEnabled := false
	if app.Spec.Ingress != nil {
		tlsEnabled = app.Spec.Ingress.TLS
	}
	if target.Config.Ingress != nil && target.Config.Ingress.TLS != nil {
		tlsEnabled = *target.Config.Ingress.TLS
	}

	// TLS secret name includes env to avoid cross-environment collisions
	tlsSecretName := fmt.Sprintf("%s-tls", app.Name)
	if target.Config.Name != "" {
		tlsSecretName = fmt.Sprintf("%s-%s-tls", app.Name, target.Config.Name)
	}
	cert := resolveCertConfig(app, target.Config.Ingress, r.ConfigResolver.GetClusterIssuer(), tlsSecretName)

	ingressClassName := r.resolveIngressClassName(ctx, app)
	var nginxMiddlewares []vestav1alpha1.VestaMiddleware
	if isNginxClass(ingressClassName) {
		if nginxMiddlewares, err = r.loadNginxMiddlewares(ctx, app, target); err != nil {
			return err
		}
	}

	return retry.OnError(retry.DefaultRetry, isRetriable, func() error {
		ing := &networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{
				Name:      app.Name,
				Namespace: target.Namespace,
			},
		}

		_, err := controllerutil.CreateOrUpdate(ctx, r.Client, ing, func() error {
			ing.Labels = labels
			before := ing.Annotations
			ing.Annotations = map[string]string{}

			if ingressClassName != "" {
				ing.Annotations["kubernetes.io/ingress.class"] = ingressClassName
			}

			if app.Spec.Ingress != nil {
				for k, v := range app.Spec.Ingress.Annotations {
					ing.Annotations[k] = v
				}
			}
			// Per-environment annotations override app-level
			if target.Config.Ingress != nil {
				for k, v := range target.Config.Ingress.Annotations {
					ing.Annotations[k] = v
				}
			}

			// Stamp the resolved issuer *after* the user's annotations, so a stale
			// cert-manager.io/cluster-issuer left in the map cannot silently override the
			// provider selection. Users who genuinely want to drive TLS by annotation ask
			// for it explicitly with tlsMode: custom-annotations, which lands in Unmanaged
			// above and never reaches here.
			delete(ing.Annotations, clusterIssuerAnnotation)
			if tlsEnabled && !cert.Unmanaged && cert.ClusterIssuer != "" {
				ing.Annotations[clusterIssuerAnnotation] = cert.ClusterIssuer
			}

			// While the app is at rest, or up but with nothing ready yet, the ingress
			// points at the activator instead. It has to be decided here rather than
			// patched afterwards: ing.Spec is assigned wholesale below on every reconcile,
			// so anything written from outside is reverted within thirty seconds.
			backendName := ingressBackend(app.Name,
				atRest(app.Spec.DesiredState),
				r.readyReplicasFor(ctx, app, target.Namespace),
				app.Spec.Sleep.WakeOnTrafficEnabled())
			viaActivator := backendName == activatorName

			// The activator reads these off the Ingress, so it needs no access to VestaApp
			// beyond the patch that wakes one, and learns about a change from the same
			// object it already watches for routing.
			if paths := app.Spec.Sleep.NoWakePathList(); paths != "" {
				ing.Annotations[activator.NoWakePathsAnnotation] = paths
			} else {
				delete(ing.Annotations, activator.NoWakePathsAnnotation)
			}
			// While the backend is the activator, the rules no longer say which port each
			// host really uses, so the activator reads it from here.
			ing.Annotations[activator.HostPortsAnnotation] = hostPortsAnnotationValue(domainPorts)

			rules := make([]networkingv1.IngressRule, 0, len(domains))
			for _, d := range domains {
				backendPort := domainPorts[d]
				if viaActivator {
					backendPort = activatorPort
				}
				rules = append(rules, networkingv1.IngressRule{
					Host: d,
					IngressRuleValue: networkingv1.IngressRuleValue{
						HTTP: &networkingv1.HTTPIngressRuleValue{
							Paths: []networkingv1.HTTPIngressPath{
								{
									Path:     "/",
									PathType: &pathType,
									Backend: networkingv1.IngressBackend{
										Service: &networkingv1.IngressServiceBackend{
											Name: backendName,
											Port: networkingv1.ServiceBackendPort{
												Number: backendPort,
											},
										},
									},
								},
							},
						},
					},
				})
			}

			// Keep any class already on the object (e.g. defaulted by the API server
			// at creation) — the wholesale Spec assignment below would drop it.
			existingClass := ing.Spec.IngressClassName

			ing.Spec = networkingv1.IngressSpec{
				Rules: rules,
			}

			switch {
			case ingressClassName != "":
				ing.Spec.IngressClassName = &ingressClassName
			case existingClass != nil:
				ing.Spec.IngressClassName = existingClass
			}

			// This runs for every ingress class, not only Traefik. Skipping it elsewhere
			// is what let a dangling reference survive: when the class stopped resolving
			// to Traefik, the redirect middleware was deleted while the annotation naming
			// it was left untouched, and Traefik drops the entire router for a middleware
			// that does not exist. So a non-Traefik class still has to withdraw the
			// references Vesta put there.
			isTraefik := strings.Contains(strings.ToLower(ingressClassName), "traefik")

			var platform, appRefs []string
			if isTraefik {
				if tlsEnabled && r.httpsRedirectViaMiddleware(app) {
					// redirectScheme is a no-op on requests that already arrived over
					// HTTPS, so it is safe to list unconditionally once TLS is on.
					//
					// Skipped entirely under httpsRedirect: none, where the ingress
					// controller redirects at the entrypoint and this middleware would add
					// nothing but a second way for the router to fail.
					platform = append(platform, traefikMiddlewareRef(
						target.Namespace, fmt.Sprintf("%s-https-redirect", app.Name)))
				}
				limits := traefikPanelLimits(app.Name, ing.Annotations)
				for _, name := range rateLimitMiddlewareNames(app.Name) {
					if _, ok := limits[name]; ok {
						platform = append(platform, traefikMiddlewareRef(target.Namespace, name))
					}
				}
				for _, name := range resolveAppMiddlewares(app, target.Config) {
					if name = strings.TrimSpace(name); name != "" {
						appRefs = append(appRefs, traefikMiddlewareRef(
							target.Namespace, projectedMiddlewareName(name)))
					}
				}
			}

			if isNginxClass(ingressClassName) {
				applyNginxMiddlewares(ctx, nginxMiddlewares, ing.Annotations)
				logNewNginxRules(ctx, app.Name, target.Config.Name, before, ing.Annotations)
			}

			// Everything already on the object that Vesta does not manage is the user's
			// own, and is merged rather than overwritten. Vesta-managed references are
			// dropped from this group and re-added above only when they should exist, so
			// one that should not is removed rather than carried forward forever.
			var existing []string
			if current := ing.Annotations["traefik.ingress.kubernetes.io/router.middlewares"]; current != "" {
				for _, ref := range strings.Split(current, ",") {
					if !isVestaManagedMiddlewareRef(ref, target.Namespace, app.Name) {
						existing = append(existing, ref)
					}
				}
			}

			if composed := composeMiddlewareAnnotation(platform, appRefs, existing); composed != "" {
				ing.Annotations["traefik.ingress.kubernetes.io/router.middlewares"] = composed
			} else {
				// Removing the last middleware has to clear the annotation; leaving a
				// stale value would keep routing through a Middleware that no longer exists.
				delete(ing.Annotations, "traefik.ingress.kubernetes.io/router.middlewares")
			}

			if tlsEnabled {
				if strings.Contains(strings.ToLower(ingressClassName), "traefik") {
					ing.Annotations["traefik.ingress.kubernetes.io/router.tls"] = "true"
				}
				// Unmanaged leaves spec.tls alone too — the user's annotations decide
				// whether and how this ingress terminates TLS.
				if !cert.Unmanaged {
					ing.Spec.TLS = []networkingv1.IngressTLS{
						{
							Hosts:      domains,
							SecretName: cert.SecretName,
						},
					}
				}
			}

			return nil
		})
		return err
	})
}

func (r *VestaAppReconciler) reconcileRedirectIngress(ctx context.Context, app *vestav1alpha1.VestaApp, target targetEnv) error {
	logger := log.FromContext(ctx)

	// Resolve redirect domains: per-env override → app-level
	var redirectDomains []string
	if target.Config.Ingress != nil && len(target.Config.Ingress.RedirectDomains) > 0 {
		redirectDomains = target.Config.Ingress.RedirectDomains
	} else if app.Spec.Ingress != nil && len(app.Spec.Ingress.RedirectDomains) > 0 {
		redirectDomains = app.Spec.Ingress.RedirectDomains
	}

	redirectIngressName := fmt.Sprintf("%s-redirect", app.Name)

	// If no redirect domains, clean up any existing redirect resources
	if len(redirectDomains) == 0 {
		r.cleanupRedirectResources(ctx, app, target.Namespace, redirectIngressName)
		return nil
	}

	// Resolve the primary domain (redirect target): explicit redirectTarget → first domain → template → app-level
	var primaryDomain string
	if target.Config.Ingress != nil && target.Config.Ingress.RedirectTarget != "" {
		primaryDomain = target.Config.Ingress.RedirectTarget
	} else if app.Spec.Ingress != nil && app.Spec.Ingress.RedirectTarget != "" {
		primaryDomain = app.Spec.Ingress.RedirectTarget
	} else if target.Config.Ingress != nil && len(target.Config.Ingress.Domains) > 0 {
		primaryDomain = target.Config.Ingress.Domains[0]
	} else if target.Config.Ingress != nil && target.Config.Ingress.Domain != "" {
		primaryDomain = target.Config.Ingress.Domain
	} else if tpl := r.ConfigResolver.GetDomainTemplate(); tpl != "" && target.Config.Name != "" {
		expanded := strings.ReplaceAll(tpl, "{{app}}", app.Name)
		expanded = strings.ReplaceAll(expanded, "{{env}}", target.Config.Name)
		expanded = strings.ReplaceAll(expanded, "{{domain}}", r.ConfigResolver.GetDomain())
		primaryDomain = expanded
	} else if app.Spec.Ingress != nil && app.Spec.Ingress.Domain != "" {
		primaryDomain = app.Spec.Ingress.Domain
	}

	if primaryDomain == "" {
		logger.Info("no primary domain resolved for redirect, skipping", "app", app.Name)
		return nil
	}

	// Determine scheme based on TLS setting
	scheme := "http"
	tlsEnabled := false
	if app.Spec.Ingress != nil {
		tlsEnabled = app.Spec.Ingress.TLS
	}
	if target.Config.Ingress != nil && target.Config.Ingress.TLS != nil {
		tlsEnabled = *target.Config.Ingress.TLS
	}
	if tlsEnabled {
		scheme = "https"
	}
	redirectTarget := fmt.Sprintf("%s://%s", scheme, primaryDomain)

	// Resolve ingress class
	ingressClassName := r.resolveIngressClassName(ctx, app)

	labels := r.labelsForApp(app)
	labels["vesta.sh/redirect"] = "true"
	pathType := networkingv1.PathTypePrefix

	// Determine the service port for the ingress backend (same logic as main ingress)
	servicePort := int32(80)
	if app.Spec.Service != nil && len(app.Spec.Service.Ports) > 0 {
		servicePort = app.Spec.Service.Ports[0].Port
		for _, p := range app.Spec.Service.Ports {
			if p.Name == "http" {
				servicePort = p.Port
				break
			}
		}
	}

	// Resolve TLS config for redirect domains. The redirect ingress gets its own
	// certificate because it serves different hostnames than the primary one — except
	// under a user-supplied certificate, where resolveCertConfig returns their secret and
	// the same cert is expected to cover both sets of names.
	tlsSecretName := fmt.Sprintf("%s-redirect-tls", app.Name)
	if target.Config.Name != "" {
		tlsSecretName = fmt.Sprintf("%s-%s-redirect-tls", app.Name, target.Config.Name)
	}
	cert := resolveCertConfig(app, target.Config.Ingress, r.ConfigResolver.GetClusterIssuer(), tlsSecretName)

	// For Traefik: create a Middleware CRD
	if strings.Contains(strings.ToLower(ingressClassName), "traefik") {
		if err := r.reconcileTraefikRedirectMiddleware(ctx, app, target.Namespace, redirectIngressName, primaryDomain, scheme); err != nil {
			logger.Error(err, "failed to reconcile traefik redirect middleware")
			// Fall through to create ingress anyway — annotations will reference the middleware
		}
	}

	return retry.OnError(retry.DefaultRetry, isRetriable, func() error {
		ing := &networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{
				Name:      redirectIngressName,
				Namespace: target.Namespace,
			},
		}

		_, err := controllerutil.CreateOrUpdate(ctx, r.Client, ing, func() error {
			ing.Labels = labels
			ing.Annotations = map[string]string{}

			// Apply ingress class
			if ingressClassName != "" {
				ing.Annotations["kubernetes.io/ingress.class"] = ingressClassName
			}

			// Apply controller-specific redirect annotations
			switch {
			case strings.Contains(strings.ToLower(ingressClassName), "nginx"):
				// NGINX Ingress Controller: native permanent-redirect
				ing.Annotations["nginx.ingress.kubernetes.io/permanent-redirect"] = redirectTarget + "/$request_uri"
				ing.Annotations["nginx.ingress.kubernetes.io/permanent-redirect-code"] = "301"

			case strings.Contains(strings.ToLower(ingressClassName), "traefik"):
				// Traefik: reference the Middleware we created
				middlewareRef := fmt.Sprintf("%s-%s@kubernetescrd", target.Namespace, redirectIngressName)
				ing.Annotations["traefik.ingress.kubernetes.io/router.middlewares"] = middlewareRef
			}

			// Cert-manager annotation for TLS on redirect domains. This ingress does not
			// merge user annotations, so ordering is not load-bearing here the way it is
			// on the primary ingress.
			if tlsEnabled && !cert.Unmanaged && cert.ClusterIssuer != "" {
				ing.Annotations[clusterIssuerAnnotation] = cert.ClusterIssuer
			}

			// Build ingress rules for redirect domains
			rules := make([]networkingv1.IngressRule, 0, len(redirectDomains))
			for _, d := range redirectDomains {
				if strings.TrimSpace(d) == "" {
					continue
				}
				rules = append(rules, networkingv1.IngressRule{
					Host: d,
					IngressRuleValue: networkingv1.IngressRuleValue{
						HTTP: &networkingv1.HTTPIngressRuleValue{
							Paths: []networkingv1.HTTPIngressPath{
								{
									Path:     "/",
									PathType: &pathType,
									Backend: networkingv1.IngressBackend{
										Service: &networkingv1.IngressServiceBackend{
											Name: app.Name,
											Port: networkingv1.ServiceBackendPort{
												Number: servicePort,
											},
										},
									},
								},
							},
						},
					},
				})
			}

			existingClass := ing.Spec.IngressClassName

			ing.Spec = networkingv1.IngressSpec{
				Rules: rules,
			}

			switch {
			case ingressClassName != "":
				ing.Spec.IngressClassName = &ingressClassName
			case existingClass != nil:
				ing.Spec.IngressClassName = existingClass
			}

			if tlsEnabled && !cert.Unmanaged {
				ing.Spec.TLS = []networkingv1.IngressTLS{
					{
						Hosts:      redirectDomains,
						SecretName: cert.SecretName,
					},
				}
			}

			return nil
		})
		return err
	})
}

// reconcileTraefikRedirectMiddleware creates/updates a Traefik Middleware CRD for domain redirects.
func (r *VestaAppReconciler) reconcileTraefikRedirectMiddleware(ctx context.Context, app *vestav1alpha1.VestaApp, namespace, name, primaryDomain, scheme string) error {
	middleware := &unstructured.Unstructured{}
	middleware.SetGroupVersionKind(traefikMiddlewareGVK())
	middleware.SetName(name)
	middleware.SetNamespace(namespace)
	middleware.SetLabels(r.labelsForApp(app))

	middleware.Object["spec"] = map[string]interface{}{
		"redirectRegex": map[string]interface{}{
			"regex":       "^https?://[^/]+(.*)",
			"replacement": fmt.Sprintf("%s://%s${1}", scheme, primaryDomain),
			"permanent":   true,
		},
	}

	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(traefikMiddlewareGVK())
	err := r.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, existing)
	if errors.IsNotFound(err) {
		return r.Client.Create(ctx, middleware)
	} else if err != nil {
		return err
	}
	// Update existing
	existing.Object["spec"] = middleware.Object["spec"]
	existing.SetLabels(middleware.GetLabels())
	return r.Client.Update(ctx, existing)
}

// cleanupRedirectResources removes the redirect Ingress and Traefik Middleware if they exist.
func (r *VestaAppReconciler) cleanupRedirectResources(ctx context.Context, app *vestav1alpha1.VestaApp, namespace, redirectIngressName string) {
	logger := log.FromContext(ctx)

	// Delete redirect Ingress
	ing := &networkingv1.Ingress{}
	if err := r.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: redirectIngressName}, ing); err == nil {
		if err := r.Client.Delete(ctx, ing); err != nil {
			logger.Error(err, "failed to delete redirect ingress", "namespace", namespace, "name", redirectIngressName)
		}
	}

	// Delete Traefik Middleware if it exists
	mw := &unstructured.Unstructured{}
	mw.SetGroupVersionKind(traefikMiddlewareGVK())
	if err := r.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: redirectIngressName}, mw); err == nil {
		if err := r.Client.Delete(ctx, mw); err != nil {
			logger.Error(err, "failed to delete traefik redirect middleware", "namespace", namespace, "name", redirectIngressName)
		}
	}
}

func traefikMiddlewareGVK() schema.GroupVersionKind {
	return schema.GroupVersionKind{
		Group:   "traefik.io",
		Version: "v1alpha1",
		Kind:    "Middleware",
	}
}

// reconcileHTTPSRedirectMiddleware creates or deletes the HTTPS redirect middleware per app/env.
// When TLS is enabled and ingress class is Traefik, it creates a redirectScheme middleware.
// When TLS is not enabled, it cleans up any existing middleware.
// reconcileHTTPSRedirectMiddleware creates or removes the per-app HTTPS redirect.
//
// It returns an error rather than logging one. The Ingress written immediately after names
// this middleware, and Traefik drops the whole router when a referenced middleware does not
// exist -- so a swallowed failure here is not a missing redirect, it is a 404 on every
// request to the app.
// httpsRedirectViaMiddleware reports whether this app should get a per-app redirectScheme
// Middleware. An app-level setting wins over the platform default, so one app can opt out
// without changing the cluster.
func (r *VestaAppReconciler) httpsRedirectViaMiddleware(app *vestav1alpha1.VestaApp) bool {
	if app.Spec.Ingress != nil && app.Spec.Ingress.HTTPSRedirect != "" {
		return app.Spec.Ingress.HTTPSRedirect == "middleware"
	}
	return r.ConfigResolver.GetHTTPSRedirect() == "middleware"
}

func (r *VestaAppReconciler) reconcileHTTPSRedirectMiddleware(ctx context.Context, app *vestav1alpha1.VestaApp, target targetEnv) error {
	logger := log.FromContext(ctx)
	middlewareName := fmt.Sprintf("%s-https-redirect", app.Name)

	// Determine if TLS is enabled for this env
	tlsEnabled := false
	if app.Spec.Ingress != nil {
		tlsEnabled = app.Spec.Ingress.TLS
	}
	if target.Config.Ingress != nil && target.Config.Ingress.TLS != nil {
		tlsEnabled = *target.Config.Ingress.TLS
	}

	// Determine ingress class
	ingressClassName := r.resolveIngressClassName(ctx, app)
	isTraefik := strings.Contains(strings.ToLower(ingressClassName), "traefik")

	if tlsEnabled && isTraefik && r.httpsRedirectViaMiddleware(app) {
		// Create/update the redirect middleware
		middleware := &unstructured.Unstructured{}
		middleware.SetGroupVersionKind(traefikMiddlewareGVK())
		middleware.SetName(middlewareName)
		middleware.SetNamespace(target.Namespace)
		middleware.SetLabels(r.labelsForApp(app))

		middleware.Object["spec"] = map[string]interface{}{
			"redirectScheme": map[string]interface{}{
				"scheme":    "https",
				"permanent": true,
			},
		}

		existing := &unstructured.Unstructured{}
		existing.SetGroupVersionKind(traefikMiddlewareGVK())
		err := r.Client.Get(ctx, client.ObjectKey{Namespace: target.Namespace, Name: middlewareName}, existing)
		if errors.IsNotFound(err) {
			if err := r.Client.Create(ctx, middleware); err != nil {
				return fmt.Errorf("create HTTPS redirect middleware %s/%s: %w", target.Namespace, middlewareName, err)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("read HTTPS redirect middleware %s/%s: %w", target.Namespace, middlewareName, err)
		}
		existing.Object["spec"] = middleware.Object["spec"]
		existing.SetLabels(middleware.GetLabels())
		if err := r.Client.Update(ctx, existing); err != nil {
			return fmt.Errorf("update HTTPS redirect middleware %s/%s: %w", target.Namespace, middlewareName, err)
		}
		return nil
	}

	// TLS is off, or this is not Traefik. Remove the middleware -- and note that the
	// Ingress reconcile below is what removes the annotation naming it. The two must agree
	// on the ingress class, which is why both ask resolveIngressClassName rather than
	// deciding separately.
	mw := &unstructured.Unstructured{}
	mw.SetGroupVersionKind(traefikMiddlewareGVK())
	if err := r.Client.Get(ctx, client.ObjectKey{Namespace: target.Namespace, Name: middlewareName}, mw); err == nil {
		if err := r.Client.Delete(ctx, mw); err != nil && !errors.IsNotFound(err) {
			logger.Error(err, "failed to delete HTTPS redirect middleware", "namespace", target.Namespace, "name", middlewareName)
		}
	}
	return nil
}

// setRolloutStrategy has the old pods stop before new ones start when they share a volume.
//
// By default the new pod starts first. On one volume that is two servers on the same data:
// postgres runs both, each unaware of the other, and mongo refuses the second, so the rollout
// never ends. It goes in the same update as the new pod template, so it already applies to
// the rollout that introduces it.
func setRolloutStrategy(deploy *appsv1.DeploymentSpec, pod corev1.PodSpec) {
	for _, v := range pod.Volumes {
		if v.PersistentVolumeClaim != nil {
			deploy.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
			return
		}
	}
	// The volume is gone: back to no downtime. Anything else is left as it is.
	if deploy.Strategy.Type == appsv1.RecreateDeploymentStrategyType {
		deploy.Strategy = appsv1.DeploymentStrategy{}
	}
}

// autoscaleFloor is the fewest pods the autoscaler keeps.
func autoscaleFloor(as *vestav1alpha1.AutoscaleConfig) int32 {
	if as != nil && as.MinReplicas != nil && *as.MinReplicas > 0 {
		return *as.MinReplicas
	}
	return 1
}

func (r *VestaAppReconciler) reconcileHPA(ctx context.Context, app *vestav1alpha1.VestaApp, target targetEnv) error {
	as := target.Config.Autoscale
	labels := r.labelsForApp(app)

	// Ensure valid min/max replicas
	minReplicas := autoscaleFloor(as)
	maxReplicas := as.MaxReplicas
	if maxReplicas < minReplicas {
		maxReplicas = minReplicas
	}

	return retry.OnError(retry.DefaultRetry, isRetriable, func() error {
		hpa := &autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{
				Name:      app.Name,
				Namespace: target.Namespace,
			},
		}

		_, err := controllerutil.CreateOrUpdate(ctx, r.Client, hpa, func() error {
			hpa.Labels = labels
			hpa.Spec = autoscalingv2.HorizontalPodAutoscalerSpec{
				ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
					APIVersion: "apps/v1",
					Kind:       "Deployment",
					Name:       app.Name,
				},
				MinReplicas: &minReplicas,
				MaxReplicas: maxReplicas,
			}

			// Build metrics from config
			hpa.Spec.Metrics = nil
			for _, m := range as.Metrics {
				switch m.Type {
				case "cpu":
					hpa.Spec.Metrics = append(hpa.Spec.Metrics, autoscalingv2.MetricSpec{
						Type: autoscalingv2.ResourceMetricSourceType,
						Resource: &autoscalingv2.ResourceMetricSource{
							Name: corev1.ResourceCPU,
							Target: autoscalingv2.MetricTarget{
								Type:               autoscalingv2.UtilizationMetricType,
								AverageUtilization: m.TargetAverageUtilization,
							},
						},
					})
				case "memory":
					hpa.Spec.Metrics = append(hpa.Spec.Metrics, autoscalingv2.MetricSpec{
						Type: autoscalingv2.ResourceMetricSourceType,
						Resource: &autoscalingv2.ResourceMetricSource{
							Name: corev1.ResourceMemory,
							Target: autoscalingv2.MetricTarget{
								Type:               autoscalingv2.UtilizationMetricType,
								AverageUtilization: m.TargetAverageUtilization,
							},
						},
					})
				}
			}

			// Default to 80% CPU if no metrics specified
			if len(hpa.Spec.Metrics) == 0 {
				defaultCPU := int32(80)
				hpa.Spec.Metrics = []autoscalingv2.MetricSpec{
					{
						Type: autoscalingv2.ResourceMetricSourceType,
						Resource: &autoscalingv2.ResourceMetricSource{
							Name: corev1.ResourceCPU,
							Target: autoscalingv2.MetricTarget{
								Type:               autoscalingv2.UtilizationMetricType,
								AverageUtilization: &defaultCPU,
							},
						},
					},
				}
			}

			if as.Behavior != nil {
				hpa.Spec.Behavior = as.Behavior
			} else {
				// Default: 5-minute stabilization window for scale-down to avoid flapping
				stabilizationSec := int32(300)
				hpa.Spec.Behavior = &autoscalingv2.HorizontalPodAutoscalerBehavior{
					ScaleDown: &autoscalingv2.HPAScalingRules{
						StabilizationWindowSeconds: &stabilizationSec,
					},
				}
			}

			return nil
		})
		return err
	})
}

func (r *VestaAppReconciler) reconcileCronJobs(ctx context.Context, app *vestav1alpha1.VestaApp, target targetEnv, projectLabels, projectAnnotations map[string]string) error {
	logger := log.FromContext(ctx)
	labels := r.labelsForApp(app)

	// Build the set of desired cronjob names so we can clean up orphans.
	// Disabled cronjobs are still desired — they are kept around suspended.
	desiredCronJobs := map[string]bool{}
	for _, cj := range app.Spec.Cronjobs {
		desiredCronJobs[fmt.Sprintf("%s-%s", app.Name, cj.Name)] = true
	}

	// Fetch project for imagePullSecrets and its security profile. Going on after a failed
	// read would restart the pods under the platform's profile instead.
	var project vestav1alpha1.VestaProject
	if err := r.Get(ctx, client.ObjectKey{Namespace: app.Namespace, Name: app.Spec.Project}, &project); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("reading project %s: %w", app.Spec.Project, err)
	}
	projectPullSecrets := project.Spec.ImagePullSecrets

	for _, cj := range app.Spec.Cronjobs {
		cronjobName := fmt.Sprintf("%s-%s", app.Name, cj.Name)

		// A disabled cronjob is still reconciled, but suspended so it never fires.
		// Keeping the object means schedule, history and manual triggers survive.
		suspend := !r.isCronjobEnabled(cj, target.Config.Name) || neverStarted(app)

		// Resolve effective schedule (per-environment override wins)
		effectiveSchedule := r.resolveCronjobSchedule(cj, target.Config.Name)

		// Build the container: same image, env, secrets, volumes as the main app — only override command
		container := r.buildContainer(app, cj.Resources, target.Config.Name, target.Config.Image)
		container.Name = "job"
		container.Command = []string{"/bin/sh", "-c", cj.Command}
		container.Args = nil
		container.Ports = nil
		container.LivenessProbe = nil
		container.ReadinessProbe = nil

		// Auto-inject per-app secret if it exists in the target namespace
		appSecretName := app.Name + "-secrets"
		appSecrets := &corev1.Secret{}
		if err := r.Get(ctx, client.ObjectKey{Namespace: target.Namespace, Name: appSecretName}, appSecrets); err == nil {
			alreadyBound := false
			for _, sb := range app.Spec.Runtime.Secrets {
				if sb.SecretRef != nil && sb.SecretRef.Name == appSecretName {
					alreadyBound = true
					break
				}
			}
			if !alreadyBound {
				container.EnvFrom = append(container.EnvFrom, corev1.EnvFromSource{
					SecretRef: &corev1.SecretEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{Name: appSecretName},
					},
				})
			}
		}

		// Auto-inject the per-app ConfigMap ("{appName}-envvars") as envFrom if it exists.
		appEnvVarsCM := app.Name + "-envvars"
		cm := &corev1.ConfigMap{}
		if err := r.Get(ctx, client.ObjectKey{Namespace: target.Namespace, Name: appEnvVarsCM}, cm); err == nil {
			container.EnvFrom = append(container.EnvFrom, corev1.EnvFromSource{
				ConfigMapRef: &corev1.ConfigMapEnvSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: appEnvVarsCM},
				},
			})
		}

		podSpec := r.buildPodSpec(app, container, projectPullSecrets, target.Config.ImagePullSecrets, project.Spec.SecurityProfile)
		podSpec.ServiceAccountName = app.Name
		switch cj.RestartPolicy {
		case "Never":
			podSpec.RestartPolicy = corev1.RestartPolicyNever
		default:
			podSpec.RestartPolicy = corev1.RestartPolicyOnFailure
		}

		cronjobLabels := make(map[string]string)
		for k, v := range labels {
			cronjobLabels[k] = v
		}
		cronjobLabels["kubernetes.getvesta.sh/cronjob"] = cj.Name
		for k, v := range projectLabels {
			cronjobLabels[k] = v
		}
		if app.Spec.CustomConfig != nil {
			for k, v := range app.Spec.CustomConfig.Labels {
				cronjobLabels[k] = v
			}
		}

		cronjobAnnotations := make(map[string]string)
		for k, v := range projectAnnotations {
			cronjobAnnotations[k] = v
		}
		if app.Spec.CustomConfig != nil {
			for k, v := range app.Spec.CustomConfig.Annotations {
				cronjobAnnotations[k] = v
			}
		}

		successLimit := int32(3)
		failedLimit := int32(1)

		err := retry.OnError(retry.DefaultRetry, isRetriable, func() error {
			cronJob := &batchv1.CronJob{
				ObjectMeta: metav1.ObjectMeta{
					Name:      cronjobName,
					Namespace: target.Namespace,
				},
			}

			_, createErr := controllerutil.CreateOrUpdate(ctx, r.Client, cronJob, func() error {
				cronJob.Labels = cronjobLabels
				cronJob.Annotations = cronjobAnnotations
				ttl := int32(60) // cleanup finished job pods after 1 minute
				jobSpec := batchv1.JobSpec{
					TTLSecondsAfterFinished: &ttl,
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Labels: cronjobLabels,
						},
						Spec: podSpec,
					},
				}
				if cj.BackoffLimit != nil {
					jobSpec.BackoffLimit = cj.BackoffLimit
				}
				cronJob.Spec = batchv1.CronJobSpec{
					Schedule:                   effectiveSchedule,
					Suspend:                    &suspend,
					ConcurrencyPolicy:          batchv1.ForbidConcurrent,
					SuccessfulJobsHistoryLimit: &successLimit,
					FailedJobsHistoryLimit:     &failedLimit,
					JobTemplate: batchv1.JobTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Labels: cronjobLabels,
						},
						Spec: jobSpec,
					},
				}
				return nil
			})
			return createErr
		})
		if err != nil {
			return fmt.Errorf("reconcile cronjob %s in %s: %w", cronjobName, target.Namespace, err)
		}

		logger.Info("cronjob reconciled", "namespace", target.Namespace, "cronjob", cronjobName, "suspended", suspend)
	}

	// Clean up orphaned CronJobs: CronJobs that belong to this app but are no longer in spec
	var existingCronJobs batchv1.CronJobList
	if err := r.List(ctx, &existingCronJobs, client.InNamespace(target.Namespace), client.MatchingLabels{
		"kubernetes.getvesta.sh/app": app.Name,
	}); err != nil {
		return fmt.Errorf("list cronjobs for cleanup in %s: %w", target.Namespace, err)
	}

	for i := range existingCronJobs.Items {
		existing := &existingCronJobs.Items[i]
		if !desiredCronJobs[existing.Name] {
			if err := r.Delete(ctx, existing); err != nil && !errors.IsNotFound(err) {
				return fmt.Errorf("delete orphaned cronjob %s/%s: %w", target.Namespace, existing.Name, err)
			}
			logger.Info("deleted orphaned cronjob", "namespace", target.Namespace, "cronjob", existing.Name)
		}
	}

	return nil
}

// isCronjobEnabled reports whether a cronjob should fire in a given environment.
// A per-environment override wins over the cronjob-level flag; both default to enabled.
func (r *VestaAppReconciler) isCronjobEnabled(cj vestav1alpha1.CronjobConfig, envName string) bool {
	for _, envOverride := range cj.Environments {
		if envOverride.Name == envName && envOverride.Enabled != nil {
			return *envOverride.Enabled
		}
	}
	if cj.Enabled != nil {
		return *cj.Enabled
	}
	return true
}

// resolveCronjobSchedule returns the effective schedule for a cronjob in a given environment.
// If a per-environment schedule override exists, it takes precedence over the default.
func (r *VestaAppReconciler) resolveCronjobSchedule(cj vestav1alpha1.CronjobConfig, envName string) string {
	for _, envOverride := range cj.Environments {
		if envOverride.Name == envName && envOverride.Schedule != "" {
			return envOverride.Schedule
		}
	}
	return cj.Schedule
}

func (r *VestaAppReconciler) updateStatus(ctx context.Context, key client.ObjectKey) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var app vestav1alpha1.VestaApp
		if err := r.Get(ctx, key, &app); err != nil {
			return err
		}

		now := time.Now().UTC().Format(time.RFC3339)

		// --- Compute phase from actual Deployment + Pod health ---
		targetNamespaces, err := r.resolveTargetNamespaces(ctx, &app)
		if err != nil {
			// Can't resolve — keep current phase, just update metadata
			app.Status.LastDeployedAt = now
			return r.Status().Update(ctx, &app)
		}

		var totalDesired, totalAvailable, totalReady int32
		deploymentsObserved := 0
		hasCrashLoop := false
		hasImagePullErr := false
		autoscaleActive := false
		var issues []appIssue

		for _, target := range targetNamespaces {
			// Check if any environment has autoscale
			if target.Config.Autoscale != nil && target.Config.Autoscale.Enabled {
				autoscaleActive = true
			}

			// Get the Deployment for this environment
			var deploy appsv1.Deployment
			deployKey := client.ObjectKey{Namespace: target.Namespace, Name: app.Name}
			if err := r.Get(ctx, deployKey, &deploy); err != nil {
				continue // Deployment may not exist yet
			}
			deploymentsObserved++
			envIssues := diagnoseDeployment(target.Config.Name, &deploy)

			if deploy.Spec.Replicas != nil {
				totalDesired += *deploy.Spec.Replicas
			}
			totalAvailable += deploy.Status.AvailableReplicas
			totalReady += deploy.Status.ReadyReplicas

			// Check pods for CrashLoopBackOff / ImagePullBackOff
			// Exclude CronJob/Job pods — they have the "kubernetes.getvesta.sh/cronjob" label
			var podList corev1.PodList
			if err := r.List(ctx, &podList,
				client.InNamespace(target.Namespace),
				client.MatchingLabels{"kubernetes.getvesta.sh/app": app.Name},
			); err != nil {
				issues = append(issues, envIssues...)
				issues = append(issues, diagnoseShortfall(target.Config.Name, &deploy, envIssues)...)
				continue
			}

			envIssues = append(envIssues, diagnosePods(target.Config.Name, podList.Items)...)
			issues = append(issues, envIssues...)
			issues = append(issues, diagnoseShortfall(target.Config.Name, &deploy, envIssues)...)

			for _, pod := range podList.Items {
				// Skip pods that belong to cron jobs
				if _, isCronPod := pod.Labels["kubernetes.getvesta.sh/cronjob"]; isCronPod {
					continue
				}
				for _, cs := range pod.Status.ContainerStatuses {
					if cs.State.Waiting != nil {
						switch cs.State.Waiting.Reason {
						case "CrashLoopBackOff":
							hasCrashLoop = true
						case "ImagePullBackOff", "ErrImagePull":
							hasImagePullErr = true
						}
					}
				}
				for _, cs := range pod.Status.InitContainerStatuses {
					if cs.State.Waiting != nil {
						switch cs.State.Waiting.Reason {
						case "CrashLoopBackOff":
							hasCrashLoop = true
						case "ImagePullBackOff", "ErrImagePull":
							hasImagePullErr = true
						}
					}
				}
			}
		}

		// Determine phase. A resting state is read from the spec rather than inferred
		// from the absence of pods: "no replicas because we were told to sleep" and "no
		// replicas because something went wrong" look identical from the cluster, and
		// only the spec distinguishes them.
		resting, isResting := restingPhase(app.Spec.DesiredState)
		zeroed, isZeroed := zeroReplicaPhase(deploymentsObserved, totalDesired)
		switch {
		case isResting:
			app.Status.Phase = resting
		case isZeroed:
			// Scaled to zero on purpose. Checked before the failure cases below so an app
			// with no pods is not diagnosed from the absence of them.
			app.Status.Phase = zeroed
		case hasImagePullErr:
			app.Status.Phase = "Failed"
		case hasCrashLoop:
			app.Status.Phase = "CrashLoopBackOff"
		case totalDesired > 0 && totalAvailable == 0:
			app.Status.Phase = "Deploying"
		case totalDesired > 0 && totalAvailable < totalDesired:
			app.Status.Phase = "Degraded"
		case totalDesired > 0 && totalAvailable >= totalDesired:
			app.Status.Phase = "Running"
		default:
			app.Status.Phase = "Pending"
		}

		// Record why, not just what. A healthy app carries no reason; anything else
		// names the specific pod, container, and underlying error.
		reason, message := summarizeIssues(issues)
		switch app.Status.Phase {
		case "Running", "Sleeping", "Stopped":
			app.Status.Reason = ""
			app.Status.Message = ""
		default:
			app.Status.Reason = reason
			app.Status.Message = message
		}
		r.setReadyCondition(&app, app.Status.Phase, reason, message)

		// Populate scaling status
		app.Status.Scaling = &vestav1alpha1.ScalingStatus{
			CurrentReplicas:  totalReady,
			DesiredReplicas:  totalDesired,
			AutoscalerActive: autoscaleActive,
		}

		// --- Existing metadata updates ---
		// Record deployment history per environment. Each environment resolves its
		// own image, so history has to be compared per environment — comparing a
		// single app-wide image would attribute one environment's tag to all of them.
		if app.Spec.Image != nil {
			lastImageByEnv := map[string]string{}
			for _, rec := range app.Status.DeploymentHistory {
				lastImageByEnv[rec.Environment] = rec.Image
			}

			nextVersion := 1
			if len(app.Status.DeploymentHistory) > 0 {
				nextVersion = app.Status.DeploymentHistory[len(app.Status.DeploymentHistory)-1].Version + 1
			}

			for _, target := range targetNamespaces {
				envName := target.Config.Name
				envImage := resolveImage(&app, target.Config.Image)
				if lastImageByEnv[envName] == envImage {
					continue
				}
				app.Status.DeploymentHistory = append(app.Status.DeploymentHistory, vestav1alpha1.DeploymentRecord{
					Version:     nextVersion,
					Image:       envImage,
					Environment: envName,
					DeployedAt:  now,
				})
				lastImageByEnv[envName] = envImage
				nextVersion++
				app.Status.CurrentImage = envImage
			}

			if app.Status.CurrentImage == "" && len(app.Status.DeploymentHistory) > 0 {
				app.Status.CurrentImage = app.Status.DeploymentHistory[len(app.Status.DeploymentHistory)-1].Image
			}
		}
		// Only from a domain that is actually set: an ingress block holding just a
		// certificate issuer used to produce "http://" here, and a removed domain stayed
		// on as the app's URL.
		if app.Spec.Ingress != nil && app.Spec.Ingress.Domain != "" {
			scheme := "http"
			if app.Spec.Ingress.TLS {
				scheme = "https"
			}
			app.Status.URL = fmt.Sprintf("%s://%s", scheme, app.Spec.Ingress.Domain)
		} else {
			app.Status.URL = firstEnvironmentURL(&app)
		}
		app.Status.LastDeployedAt = now
		return r.Status().Update(ctx, &app)
	})
}

func (r *VestaAppReconciler) updateStatusFailed(ctx context.Context, app *vestav1alpha1.VestaApp, reconcileErr error) (ctrl.Result, error) {
	reason, message := classifyReconcileError(reconcileErr)

	_ = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var latest vestav1alpha1.VestaApp
		if err := r.Get(ctx, client.ObjectKeyFromObject(app), &latest); err != nil {
			return err
		}
		latest.Status.Phase = "Failed"
		// The reconcile error used to be dropped here, leaving the bare word
		// "Failed" with the cause only in the operator's logs.
		latest.Status.Reason = reason
		latest.Status.Message = truncateMessage(message)
		r.setReadyCondition(&latest, "Failed", reason, message)
		return r.Status().Update(ctx, &latest)
	})
	return ctrl.Result{}, reconcileErr
}

// setReadyCondition mirrors the reason onto a standard Ready condition so
// kubectl wait, kubectl describe, and controller-runtime tooling can read it.
func (r *VestaAppReconciler) setReadyCondition(app *vestav1alpha1.VestaApp, phase, reason, message string) {
	ready := metav1.ConditionTrue
	condReason := "AppReady"
	condMessage := "All environments are running"

	switch {
	// An app at rest is not serving, so Ready has to be false -- but the reason names the
	// instruction rather than a fault, so a deliberate sleep does not read as an outage.
	// Without this branch a stopped app reported Ready with "All environments are
	// running", since the resting phases carry no reason.
	case phase == "Sleeping":
		ready = metav1.ConditionFalse
		condReason = "Sleeping"
		condMessage = "Asleep; scaled to zero"
	case phase == "Stopped":
		ready = metav1.ConditionFalse
		condReason = "Stopped"
		condMessage = "Stopped by request"
	case reason != "":
		ready = metav1.ConditionFalse
		condReason = reason
		condMessage = truncateMessage(message)
	}

	condition := metav1.Condition{
		Type:               "Ready",
		Status:             ready,
		Reason:             condReason,
		Message:            condMessage,
		LastTransitionTime: metav1.Now(),
		ObservedGeneration: app.Generation,
	}

	for i, existing := range app.Status.Conditions {
		if existing.Type != condition.Type {
			continue
		}
		// Keep the original transition time when the state itself hasn't changed,
		// otherwise every reconcile looks like a fresh transition.
		if existing.Status == condition.Status {
			condition.LastTransitionTime = existing.LastTransitionTime
		}
		app.Status.Conditions[i] = condition
		return
	}
	app.Status.Conditions = append(app.Status.Conditions, condition)
}

// isRetriable returns true for errors that are safe to retry (conflicts and already-exists)
func isRetriable(err error) bool {
	return errors.IsConflict(err) || errors.IsAlreadyExists(err)
}

func (r *VestaAppReconciler) labelsForApp(app *vestav1alpha1.VestaApp) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":         app.Name,
		"app.kubernetes.io/managed-by":   "vesta-operator",
		"kubernetes.getvesta.sh/project": app.Spec.Project,
		"kubernetes.getvesta.sh/app":     app.Name,
	}
}

func (r *VestaAppReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&vestav1alpha1.VestaApp{}).
		Watches(
			&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.mapEnvFromSourceToApps),
		).
		Watches(
			&corev1.ConfigMap{},
			handler.EnqueueRequestsFromMapFunc(r.mapEnvFromSourceToApps),
		).
		Complete(r)
}

// mapEnvFromSourceToApps enqueues VestaApp reconciles when a Secret or ConfigMap
// that the operator may inject via envFrom is created/updated/deleted.
//
// Strategy: a per-app Secret is named "{appName}-secrets" and the per-app
// ConfigMap is "{appName}-envvars". The object's namespace is "{project}-{env}".
// We list the VestaApps whose project that can be and pick the one whose name
// matches the suffix-stripped object name. We additionally enqueue any apps in
// that project that explicitly reference the object via spec.runtime.secrets.
func (r *VestaAppReconciler) mapEnvFromSourceToApps(ctx context.Context, obj client.Object) []reconcile.Request {
	objName := obj.GetName()
	objNS := obj.GetNamespace()

	// Determine whether this object is a per-app auto-injected source, and if
	// so what the app name is.
	var autoApp string
	switch {
	case strings.HasSuffix(objName, "-secrets"):
		autoApp = strings.TrimSuffix(objName, "-secrets")
	case strings.HasSuffix(objName, "-envvars"):
		autoApp = strings.TrimSuffix(objName, "-envvars")
	}

	// List apps in the same project (VestaApps live in the operator's
	// management namespace, not the workload namespace).
	apps := &vestav1alpha1.VestaAppList{}
	if err := r.List(ctx, apps, client.MatchingFields{}); err != nil {
		// Field selectors aren't indexed; fall back to a full list.
		apps = &vestav1alpha1.VestaAppList{}
		if err := r.List(ctx, apps); err != nil {
			return nil
		}
	}

	var requests []reconcile.Request
	seen := map[string]struct{}{}
	enqueue := func(a *vestav1alpha1.VestaApp) {
		key := a.Namespace + "/" + a.Name
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKey{Namespace: a.Namespace, Name: a.Name}})
	}

	for i := range apps.Items {
		a := &apps.Items[i]
		// Namespaces are "{project}-{env}". Splitting that name at a dash cannot work,
		// because either half may contain one.
		if a.Spec.Project == "" || !strings.HasPrefix(objNS, a.Spec.Project+"-") {
			continue
		}
		if autoApp != "" && a.Name == autoApp {
			enqueue(a)
			continue
		}
		// Explicit secret bindings (only Secrets — ConfigMaps aren't bound this way).
		if _, isSecret := obj.(*corev1.Secret); isSecret {
			for _, sb := range a.Spec.Runtime.Secrets {
				if sb.SecretRef != nil && sb.SecretRef.Name == objName {
					enqueue(a)
					break
				}
			}
		}
	}

	return requests
}

// computeRolloutHash combines the PodSpec hash with a fingerprint derived from
// the ResourceVersions of the Secrets and ConfigMaps that are referenced via
// envFrom. This ensures that updates to the underlying secret/configmap data
// — which are not reflected in the PodSpec itself — also trigger a rolling
// update of the Deployment.
func computeRolloutHash(spec corev1.PodSpec, fingerprintParts []string) string {
	h := sha256.New()
	data, _ := json.Marshal(spec)
	h.Write(data)
	// Sort to keep the hash stable regardless of iteration order.
	parts := append([]string(nil), fingerprintParts...)
	sort.Strings(parts)
	for _, p := range parts {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	sum := h.Sum(nil)
	return fmt.Sprintf("%x", sum[:8])
}

// shellSplit tokenizes a command string into argv the way a POSIX shell would
// for simple cases: whitespace separates tokens, and single or double quotes
// group tokens containing spaces. A backslash escapes the next character. It
// does not attempt to interpret shell metacharacters (pipes, variables, globs)
// — those only make sense under "/bin/sh -c" and are handled by the shell-form
// path in buildContainer. If the string yields no tokens it returns nil, which
// leaves the container entrypoint at the image default.
func shellSplit(s string) []string {
	var tokens []string
	var cur strings.Builder
	hasToken := false
	var quote rune // 0, '\'' or '"'
	escaped := false

	for _, r := range s {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
			hasToken = true
		case r == '\\' && quote != '\'':
			escaped = true
			hasToken = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			hasToken = true
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if hasToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				hasToken = false
			}
		default:
			cur.WriteRune(r)
			hasToken = true
		}
	}
	if hasToken {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

// readyReplicasFor reports how many pods of an app are serving in a namespace.
//
// Used to decide whether the ingress may point back at the app. Any error reads as zero,
// which keeps traffic on the activator: standing in for an app that is actually up costs a
// proxy hop, while pointing at an app that is not up costs the request.
func (r *VestaAppReconciler) readyReplicasFor(ctx context.Context, app *vestav1alpha1.VestaApp, namespace string) int32 {
	var deploy appsv1.Deployment
	if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: app.Name}, &deploy); err != nil {
		return 0
	}
	return deploy.Status.ReadyReplicas
}

// reconcileActivator brings the wake-on-traffic proxy up or down in one namespace.
//
// Created only when some app in the namespace has opted in, and removed when the last one
// opts out -- an activator in a namespace where nothing uses it is a pod doing nothing,
// which is a poor look for a feature whose purpose is not running pods.
func (r *VestaAppReconciler) reconcileActivator(ctx context.Context, app *vestav1alpha1.VestaApp, target targetEnv) error {
	if r.ActivatorImage == "" {
		// No image configured, so there is nothing to run. An app that asked for
		// wake-on-traffic keeps its ingress pointed at itself, which fails while asleep --
		// the honest outcome when the thing that would have answered does not exist.
		return nil
	}

	var apps vestav1alpha1.VestaAppList
	if err := r.List(ctx, &apps, client.InNamespace(app.Namespace)); err != nil {
		return err
	}

	if !activatorNeeded(apps.Items, target.Namespace, app.Spec.Project) {
		return r.removeActivator(ctx, target.Namespace)
	}

	sa := buildActivatorServiceAccount(target.Namespace)
	if err := r.applyObject(ctx, sa, func() error { return nil }); err != nil {
		return fmt.Errorf("activator serviceaccount: %w", err)
	}

	// Routing permissions, in this namespace only.
	local := buildActivatorRoleBinding(activatorName, target.Namespace,
		r.ActivatorNamespaceRole, target.Namespace)
	if err := r.applyObject(ctx, local, func() error { return nil }); err != nil {
		return fmt.Errorf("activator rolebinding: %w", err)
	}

	// Wake permission, in vesta-system, where every VestaApp lives.
	wake := buildActivatorRoleBinding(activatorWakeBindingName(target.Namespace),
		app.Namespace, r.ActivatorWakeRole, target.Namespace)
	if err := r.applyObject(ctx, wake, func() error { return nil }); err != nil {
		return fmt.Errorf("activator wake binding: %w", err)
	}

	svc := buildActivatorService(target.Namespace)
	existingSvc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: svc.Name, Namespace: svc.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, existingSvc, func() error {
		existingSvc.Labels = svc.Labels
		// ClusterIP is immutable once assigned.
		existingSvc.Spec.Selector = svc.Spec.Selector
		existingSvc.Spec.Ports = svc.Spec.Ports
		return nil
	}); err != nil {
		return fmt.Errorf("activator service: %w", err)
	}

	desired := buildActivatorDeployment(target.Namespace, r.ActivatorImage, 1)
	deploy := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: desired.Name, Namespace: desired.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, deploy, func() error {
		deploy.Labels = desired.Labels
		if deploy.CreationTimestamp.IsZero() {
			deploy.Spec.Selector = desired.Spec.Selector
		}
		deploy.Spec.Replicas = desired.Spec.Replicas
		deploy.Spec.Template = desired.Spec.Template
		return nil
	}); err != nil {
		return fmt.Errorf("activator deployment: %w", err)
	}
	return nil
}

// removeActivator tears down the proxy once nothing in the namespace wants it.
//
// Best effort throughout: a leftover activator costs a small pod, while failing a reconcile
// over one would stop the app it was standing in for from being updated at all.
func (r *VestaAppReconciler) removeActivator(ctx context.Context, namespace string) error {
	objects := []client.Object{
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: activatorName, Namespace: namespace}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: activatorName, Namespace: namespace}},
		&rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: activatorName, Namespace: namespace}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: activatorName, Namespace: namespace}},
		&rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{
			Name: activatorWakeBindingName(namespace), Namespace: vestaSystemNamespace}},
	}
	for _, obj := range objects {
		if err := r.Delete(ctx, obj); err != nil && !errors.IsNotFound(err) {
			log.FromContext(ctx).Error(err, "removing activator object",
				"kind", fmt.Sprintf("%T", obj), "namespace", namespace)
		}
	}
	return nil
}

// applyObject creates an object or leaves the existing one alone.
//
// Used for the objects whose content never changes once created -- a ServiceAccount and the
// role bindings. Rewriting them on every reconcile would churn the API server for nothing.
func (r *VestaAppReconciler) applyObject(ctx context.Context, obj client.Object, mutate func() error) error {
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, obj, mutate)
	return err
}

// vestaSystemNamespace is where VestaApp objects live.
const vestaSystemNamespace = "vesta-system"
