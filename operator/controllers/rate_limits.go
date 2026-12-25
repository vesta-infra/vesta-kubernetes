package controllers

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

// Rate limits are set in two places: an app's own Rate Limiting panel, stored as
// ingress-nginx annotations, and shared rateLimit middlewares, written for Traefik. Each
// used to work only on the controller it was named after and do nothing, silently, on the
// other. This file translates both ways.

const (
	nginxLimitRPS         = "nginx.ingress.kubernetes.io/limit-rps"
	nginxLimitRPM         = "nginx.ingress.kubernetes.io/limit-rpm"
	nginxLimitConnections = "nginx.ingress.kubernetes.io/limit-connections"
	nginxLimitBurst       = "nginx.ingress.kubernetes.io/limit-burst-multiplier"

	// rateLimitProxiesAnnotation is how many proxies sit in front of Traefik. The API
	// writes it on every save, so its absence marks limits saved while Traefik ignored
	// them. Those stay unenforced until saved again: an upgrade must not start rejecting
	// a production app's visitors over a number that never did anything.
	rateLimitProxiesAnnotation = "kubernetes.getvesta.sh/rate-limit-proxies"

	// defaultBurstMultiplier is ingress-nginx's own, so one setting means the same on both.
	defaultBurstMultiplier = 5
)

func isTraefikClass(class string) bool { return strings.Contains(strings.ToLower(class), "traefik") }
func isNginxClass(class string) bool   { return strings.Contains(strings.ToLower(class), "nginx") }

// ingressAnnotations merges an app's ingress annotations with one environment's, which win.
func ingressAnnotations(app *vestav1alpha1.VestaApp, env vestav1alpha1.AppEnvironmentConfig) map[string]string {
	out := map[string]string{}
	if app.Spec.Ingress != nil {
		for k, v := range app.Spec.Ingress.Annotations {
			out[k] = v
		}
	}
	if env.Ingress != nil {
		for k, v := range env.Ingress.Annotations {
			out[k] = v
		}
	}
	return out
}

func positiveInt(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func rateLimitMiddlewareNames(app string) []string {
	return []string{app + "-limit-rps", app + "-limit-rpm", app + "-limit-connections"}
}

// traefikPanelLimits turns the panel's annotations into Traefik middleware specs, keyed by
// object name. Empty when there is nothing to enforce.
func traefikPanelLimits(app string, annotations map[string]string) map[string]map[string]interface{} {
	out := map[string]map[string]interface{}{}
	proxies, saved := annotations[rateLimitProxiesAnnotation]
	if !saved {
		return out
	}
	// Depth 0 is the address that connected to Traefik; N is the Nth from the right of
	// X-Forwarded-For. It is always explicit because inFlightReq otherwise counts per
	// hostname, which would make the limit one for all visitors together.
	perClient := func() map[string]interface{} {
		return map[string]interface{}{"ipStrategy": map[string]interface{}{"depth": positiveInt(proxies)}}
	}
	multiplier := positiveInt(annotations[nginxLimitBurst])
	if multiplier == 0 {
		multiplier = defaultBurstMultiplier
	}
	names := rateLimitMiddlewareNames(app)
	for i, limit := range []struct{ key, period string }{{nginxLimitRPS, "1s"}, {nginxLimitRPM, "1m"}} {
		if n := positiveInt(annotations[limit.key]); n > 0 {
			out[names[i]] = map[string]interface{}{"rateLimit": map[string]interface{}{
				"average": n, "burst": n * multiplier, "period": limit.period, "sourceCriterion": perClient(),
			}}
		}
	}
	if n := positiveInt(annotations[nginxLimitConnections]); n > 0 {
		out[names[2]] = map[string]interface{}{"inFlightReq": map[string]interface{}{
			"amount": n, "sourceCriterion": perClient(),
		}}
	}
	return out
}

// reconcileRateLimitMiddlewares writes the panel's limits as Traefik middlewares and
// removes the ones no longer set. It runs before the Ingress is written, because Traefik
// drops a router that names a middleware it cannot find.
func (r *VestaAppReconciler) reconcileRateLimitMiddlewares(ctx context.Context, app *vestav1alpha1.VestaApp, target targetEnv) error {
	if !isTraefikClass(r.resolveIngressClassName(ctx, app)) {
		return nil
	}
	wanted := traefikPanelLimits(app.Name, ingressAnnotations(app, target.Config))
	for _, name := range rateLimitMiddlewareNames(app.Name) {
		spec, keep := wanted[name]
		existing := &unstructured.Unstructured{}
		existing.SetGroupVersionKind(traefikMiddlewareGVK())
		err := r.Get(ctx, client.ObjectKey{Namespace: target.Namespace, Name: name}, existing)
		if !keep && (errors.IsNotFound(err) || meta.IsNoMatchError(err)) {
			continue
		}
		if err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("read rate limit middleware %s/%s: %w", target.Namespace, name, err)
		}
		found := err == nil
		switch {
		case !keep:
			// Deleted by deleteUnusedRateLimitMiddlewares, once the Ingress has let go.
			continue
		case found:
			existing.Object["spec"] = spec
			existing.SetLabels(r.labelsForApp(app))
			err = r.Update(ctx, existing)
		default:
			existing.SetName(name)
			existing.SetNamespace(target.Namespace)
			existing.SetLabels(r.labelsForApp(app))
			existing.Object["spec"] = spec
			err = r.Create(ctx, existing)
		}
		if err != nil {
			return fmt.Errorf("write rate limit middleware %s/%s: %w", target.Namespace, name, err)
		}
	}
	return nil
}

// deleteUnusedRateLimitMiddlewares runs after the Ingress is written, so no router is left
// naming a middleware that has gone.
func (r *VestaAppReconciler) deleteUnusedRateLimitMiddlewares(ctx context.Context, app *vestav1alpha1.VestaApp, target targetEnv) {
	wanted := map[string]map[string]interface{}{}
	if isTraefikClass(r.resolveIngressClassName(ctx, app)) {
		wanted = traefikPanelLimits(app.Name, ingressAnnotations(app, target.Config))
	}
	r.deleteRateLimitMiddlewares(ctx, app.Name, target.Namespace, wanted)
}

func (r *VestaAppReconciler) deleteRateLimitMiddlewares(ctx context.Context, app, namespace string, keep map[string]map[string]interface{}) {
	for _, name := range rateLimitMiddlewareNames(app) {
		if _, kept := keep[name]; kept {
			continue
		}
		mw := &unstructured.Unstructured{}
		mw.SetGroupVersionKind(traefikMiddlewareGVK())
		if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, mw); err != nil {
			continue
		}
		if err := r.Delete(ctx, mw); err != nil && !errors.IsNotFound(err) {
			log.FromContext(ctx).Error(err, "failed to delete rate limit middleware", "namespace", namespace, "name", name)
		}
	}
}

// nginxLimit is a rateLimit middleware in ingress-nginx's terms.
type nginxLimit struct {
	key        string
	limit      int64
	multiplier int64
}

// nginxRateLimit converts a rateLimit middleware. ingress-nginx takes whole requests per
// second or per minute, and always counts per client address.
func nginxRateLimit(rl *vestav1alpha1.RateLimitMiddleware) (nginxLimit, error) {
	if rl == nil || rl.Average <= 0 {
		return nginxLimit{}, fmt.Errorf("rateLimit has no average, so it limits nothing")
	}
	if src := rl.SourceCriterion; src != nil {
		header := strings.ToLower(src.RequestHeaderName)
		if src.RequestHost || (header != "" && header != "x-forwarded-for" && header != "x-real-ip") {
			return nginxLimit{}, fmt.Errorf("NGINX can only rate limit by client IP; remove sourceCriterion")
		}
	}
	period := time.Second
	if rl.Period != "" {
		p, err := time.ParseDuration(rl.Period)
		if err != nil || p <= 0 {
			return nginxLimit{}, fmt.Errorf("rateLimit period %q is not a duration", rl.Period)
		}
		period = p
	}
	perMinute := int64(math.Round(float64(rl.Average) * float64(time.Minute) / float64(period)))
	if perMinute < 1 {
		return nginxLimit{}, fmt.Errorf("NGINX cannot limit to fewer than one request a minute")
	}
	out := nginxLimit{key: nginxLimitRPM, limit: perMinute}
	if perMinute%60 == 0 {
		out = nginxLimit{key: nginxLimitRPS, limit: perMinute / 60}
	}
	out.multiplier = 1
	if rl.Burst > out.limit {
		out.multiplier = (rl.Burst + out.limit - 1) / out.limit
	}
	return out, nil
}

// applyNginxRateLimit adds a limit to an Ingress. Where several set the same one, or the
// panel does too, the strictest wins.
func applyNginxRateLimit(limit nginxLimit, panelLimits bool, annotations map[string]string) {
	if current := positiveInt(annotations[limit.key]); current == 0 || limit.limit < current {
		annotations[limit.key] = strconv.FormatInt(limit.limit, 10)
	}
	// One multiplier covers every limit on the Ingress. The panel's own burst is kept
	// when it set a rate.
	if panelLimits {
		return
	}
	if current := positiveInt(annotations[nginxLimitBurst]); current == 0 || limit.multiplier < current {
		annotations[nginxLimitBurst] = strconv.FormatInt(limit.multiplier, 10)
	}
}

// nginxInstalled reports whether an ingress class the app reconciler treats as NGINX exists.
func (r *VestaMiddlewareReconciler) nginxInstalled(ctx context.Context) bool {
	var classes networkingv1.IngressClassList
	if err := r.List(ctx, &classes); err != nil {
		return false
	}
	for _, class := range classes.Items {
		if isNginxClass(class.Name) {
			return true
		}
	}
	return false
}
