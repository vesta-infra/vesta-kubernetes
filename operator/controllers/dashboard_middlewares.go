package controllers

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

const (
	// dashboardMiddlewaresAnnotation holds the ordered middlewares for Vesta's own domain,
	// on the Ingress that serves it. The API writes it (dashboardMiddlewaresAnnotation there).
	dashboardMiddlewaresAnnotation = "kubernetes.getvesta.sh/middlewares"
	// dashboardAppliedAnnotation records what was done about it, so it can be undone. The
	// rest of that Ingress belongs to the Helm chart and whoever set its values.
	dashboardAppliedAnnotation = "kubernetes.getvesta.sh/middlewares-applied"

	traefikRouterMiddlewares = "traefik.ingress.kubernetes.io/router.middlewares"
)

type dashboardApplied struct {
	// For is the list this is the result of. The API compares it to tell when it is done.
	For     string                      `json:"for"`
	Changed map[string]annotationChange `json:"changed,omitempty"`
}

// annotationChange holds a nil where the annotation was, or is now, absent.
type annotationChange struct {
	Before *string `json:"before"`
	After  *string `json:"after"`
}

// DashboardMiddlewareReconciler applies the middlewares chosen for Vesta's own domain.
type DashboardMiddlewareReconciler struct {
	client.Client
}

func isDashboardIngress(o client.Object) bool {
	l := o.GetLabels()
	return l["app.kubernetes.io/part-of"] == "vesta" && l["app.kubernetes.io/component"] == "ui"
}

func dashboardIngresses(ctx context.Context, c client.Reader) ([]networkingv1.Ingress, error) {
	var list networkingv1.IngressList
	err := c.List(ctx, &list, client.MatchingLabels{"app.kubernetes.io/part-of": "vesta", "app.kubernetes.io/component": "ui"})
	return list.Items, err
}

func splitNames(value string) []string {
	var out []string
	for _, name := range strings.Split(value, ",") {
		if name = strings.TrimSpace(name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// dashboardUnsuitable says whether a middleware would break the dashboard. It mirrors
// dashboardRefusal in the API, for one changed after it was attached.
func dashboardUnsuitable(spec vestav1alpha1.VestaMiddlewareSpec) bool {
	kind := spec.Type
	if kind == "raw" && spec.Raw != nil {
		var body map[string]json.RawMessage
		if json.Unmarshal(spec.Raw.Raw, &body) == nil {
			for key := range body {
				kind = key
			}
		}
	}
	switch strings.ToLower(kind) {
	case "basicauth", "digestauth", "stripprefix", "stripprefixregex":
		return true
	}
	return false
}

func (r *DashboardMiddlewareReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var ing networkingv1.Ingress
	if err := r.Get(ctx, req.NamespacedName, &ing); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	wanted, asked := ing.Annotations[dashboardMiddlewaresAnnotation]
	recorded, done := ing.Annotations[dashboardAppliedAnnotation]
	if !isDashboardIngress(&ing) || (!asked && !done) {
		return ctrl.Result{}, nil
	}

	base := withoutApplied(ing.Annotations, recorded)
	next := maps.Clone(base)

	class, err := r.className(ctx, &ing)
	if err != nil {
		return ctrl.Result{}, err
	}
	middlewares, err := r.load(ctx, splitNames(wanted))
	if err != nil {
		return ctrl.Result{}, err
	}
	switch {
	case strings.Contains(strings.ToLower(class), "traefik"):
		var refs []string
		for _, mw := range middlewares {
			name := projectedMiddlewareName(mw.Name)
			projection := &unstructured.Unstructured{}
			projection.SetGroupVersionKind(traefikMiddlewareGVK())
			err := r.Get(ctx, client.ObjectKey{Namespace: ing.Namespace, Name: name}, projection)
			if errors.IsNotFound(err) {
				// Traefik answers 404 for a route naming a middleware that does not exist.
				// Everything stays as it is until the projection does.
				log.FromContext(ctx).Info("waiting for a middleware before applying it to the dashboard", "middleware", mw.Name)
				return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
			}
			if err != nil {
				return ctrl.Result{}, fmt.Errorf("read projection of %s: %w", mw.Name, err)
			}
			refs = append(refs, traefikMiddlewareRef(ing.Namespace, name))
		}
		if len(refs) > 0 {
			next[traefikRouterMiddlewares] = composeMiddlewareAnnotation(nil, refs, splitNames(base[traefikRouterMiddlewares]))
		}
	case isNginxClass(class):
		applyNginxMiddlewares(ctx, middlewares, next)
	}

	delete(next, dashboardAppliedAnnotation)
	if len(splitNames(wanted)) == 0 {
		delete(next, dashboardMiddlewaresAnnotation)
	} else {
		record, err := json.Marshal(dashboardApplied{For: wanted, Changed: changedAnnotations(base, next)})
		if err != nil {
			return ctrl.Result{}, err
		}
		next[dashboardAppliedAnnotation] = string(record)
	}
	if maps.Equal(next, ing.Annotations) {
		return ctrl.Result{}, nil
	}
	// Refused if the Ingress changed meanwhile, as when a Helm upgrade runs; then it is redone.
	patch := client.MergeFromWithOptions(ing.DeepCopy(), client.MergeFromWithOptimisticLock{})
	ing.Annotations = next
	return ctrl.Result{}, r.Patch(ctx, &ing, patch)
}

// withoutApplied gives the annotations as they would be had nothing been applied. One that
// no longer has the value written here was changed by somebody else, and theirs stands.
func withoutApplied(live map[string]string, recorded string) map[string]string {
	base := maps.Clone(live)
	delete(base, dashboardAppliedAnnotation)
	var record dashboardApplied
	if recorded == "" || json.Unmarshal([]byte(recorded), &record) != nil {
		return base
	}
	for key, change := range record.Changed {
		value, present := live[key]
		if present != (change.After != nil) || (present && value != *change.After) {
			continue
		}
		if change.Before == nil {
			delete(base, key)
		} else {
			base[key] = *change.Before
		}
	}
	return base
}

func changedAnnotations(before, after map[string]string) map[string]annotationChange {
	at := func(m map[string]string, key string) *string {
		if v, ok := m[key]; ok {
			return &v
		}
		return nil
	}
	out := map[string]annotationChange{}
	for _, m := range []map[string]string{before, after} {
		for key := range m {
			b, a := at(before, key), at(after, key)
			if key != dashboardMiddlewaresAnnotation && ((b == nil) != (a == nil) || (b != nil && *b != *a)) {
				out[key] = annotationChange{Before: b, After: a}
			}
		}
	}
	return out
}

// className is the class serving an Ingress: its own, or the cluster's default.
func (r *DashboardMiddlewareReconciler) className(ctx context.Context, ing *networkingv1.Ingress) (string, error) {
	if ing.Spec.IngressClassName != nil && *ing.Spec.IngressClassName != "" {
		return *ing.Spec.IngressClassName, nil
	}
	var classes networkingv1.IngressClassList
	if err := r.List(ctx, &classes); err != nil {
		return "", fmt.Errorf("list ingress classes: %w", err)
	}
	for _, class := range classes.Items {
		if class.Annotations[networkingv1.AnnotationIsDefaultIngressClass] == "true" || len(classes.Items) == 1 {
			return class.Name, nil
		}
	}
	return "", nil
}

func (r *DashboardMiddlewareReconciler) load(ctx context.Context, names []string) ([]vestav1alpha1.VestaMiddleware, error) {
	var out []vestav1alpha1.VestaMiddleware
	for _, name := range names {
		var mw vestav1alpha1.VestaMiddleware
		err := r.Get(ctx, client.ObjectKey{Namespace: middlewareHomeNamespace, Name: name}, &mw)
		if errors.IsNotFound(err) || (err == nil && dashboardUnsuitable(mw.Spec)) {
			log.FromContext(ctx).Info("middleware left off the dashboard: it is gone, or would break signing in", "middleware", name)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read middleware %s: %w", name, err)
		}
		out = append(out, mw)
	}
	return out, nil
}

// dashboardNamespaces is where the dashboard needs a projection of this middleware: where it
// is asked for, and where the Ingress still names it. Withdrawing one that is still named
// would take the dashboard down until the name is gone too.
func dashboardNamespaces(ctx context.Context, c client.Reader, name string) ([]string, error) {
	ingresses, err := dashboardIngresses(ctx, c)
	if err != nil {
		return nil, fmt.Errorf("list the dashboard ingress: %w", err)
	}
	var out []string
	for i := range ingresses {
		if slices.Contains(dashboardMiddlewareNames(&ingresses[i]), name) {
			out = append(out, ingresses[i].Namespace)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	var mw vestav1alpha1.VestaMiddleware
	err = c.Get(ctx, client.ObjectKey{Namespace: middlewareHomeNamespace, Name: name}, &mw)
	if err != nil && !errors.IsNotFound(err) {
		return nil, err
	}
	if err == nil && dashboardUnsuitable(mw.Spec) {
		return nil, nil
	}
	return out, nil
}

// dashboardMiddlewareNames lists the middlewares asked for on an Ingress and those it names.
func dashboardMiddlewareNames(ing client.Object) []string {
	names := splitNames(ing.GetAnnotations()[dashboardMiddlewaresAnnotation])
	prefix := ing.GetNamespace() + "-" + middlewareProjectionPrefix
	for _, ref := range splitNames(ing.GetAnnotations()[traefikRouterMiddlewares]) {
		if name, ours := strings.CutPrefix(strings.TrimSuffix(ref, "@kubernetescrd"), prefix); ours && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// middlewaresOnDashboard asks for the projections to be looked at again when the dashboard's
// Ingress changes. On an update it runs for the old object and the new one.
func middlewaresOnDashboard(_ context.Context, o client.Object) []ctrl.Request {
	if !isDashboardIngress(o) {
		return nil
	}
	var out []ctrl.Request
	for _, name := range dashboardMiddlewareNames(o) {
		out = append(out, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: middlewareHomeNamespace, Name: name}})
	}
	return out
}

func (r *DashboardMiddlewareReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("dashboard-middlewares").
		For(&networkingv1.Ingress{}, builder.WithPredicates(predicate.NewPredicateFuncs(isDashboardIngress))).
		// NGINX settings are copied from the middleware, so an edit has to be copied again.
		Watches(&vestav1alpha1.VestaMiddleware{}, handler.EnqueueRequestsFromMapFunc(
			func(ctx context.Context, _ client.Object) []ctrl.Request {
				ingresses, err := dashboardIngresses(ctx, mgr.GetClient())
				if err != nil {
					log.FromContext(ctx).Error(err, "could not list the dashboard ingress")
					return nil
				}
				var out []ctrl.Request
				for i := range ingresses {
					out = append(out, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(&ingresses[i])})
				}
				return out
			})).
		Complete(r)
}
