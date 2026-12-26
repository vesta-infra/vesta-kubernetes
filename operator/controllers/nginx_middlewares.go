package controllers

import (
	"context"
	"crypto/sha1" //nolint:gosec // the {SHA} htpasswd scheme, as Traefik builds it for this secret type
	"encoding/base64"
	stderrors "errors"
	"fmt"
	"net/netip"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

// Middlewares are written for Traefik. This file applies the ones with a faithful
// ingress-nginx equivalent -- rateLimit, basicAuth, ipAllowList and the CORS half of
// headers -- as annotations on the app's Ingress.
//
// ingress-nginx ignores most annotations it cannot validate rather than refusing traffic,
// so a bad value here would silently open an app somebody meant to protect. Everything
// written is therefore reduced to what it is known to accept, and where a restriction
// cannot be expressed the result is one that denies.

const (
	nginxAnnotation    = "nginx.ingress.kubernetes.io/"
	nginxAuthType      = nginxAnnotation + "auth-type"
	nginxAuthSecret    = nginxAnnotation + "auth-secret"
	nginxAuthRealm     = nginxAnnotation + "auth-realm"
	nginxWhitelist     = nginxAnnotation + "whitelist-source-range"
	nginxAllowlist     = nginxAnnotation + "allowlist-source-range" // the newer name; wins where both are set
	nginxEnableCORS    = nginxAnnotation + "enable-cors"
	nginxCORSPrefix    = nginxAnnotation + "cors-"
	denyEveryoneSource = "0.0.0.0/32"
)

var (
	nginxUnsafeRealm = regexp.MustCompile(`[^A-Za-z0-9 _-]+`)
	nginxCORSOrigin  = regexp.MustCompile(`^([a-z]+://(\*\.)?[A-Za-z0-9\-.]+(:\d+)?|\*|null)$`)
	nginxHeaderName  = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	nginxMethodName  = regexp.MustCompile(`^[A-Za-z]+$`)
)

// nginxSupport says whether a middleware does anything on NGINX, and what is lost.
func nginxSupport(spec vestav1alpha1.VestaMiddlewareSpec) (active bool, notice string) {
	switch spec.Type {
	case "rateLimit":
		if _, err := nginxRateLimit(spec.RateLimit); err != nil {
			return false, err.Error()
		}
		return true, ""
	case "basicAuth":
		notice = "On NGINX, each password check holds up other apps too. Use this only on low-traffic apps"
		if spec.BasicAuth != nil && spec.BasicAuth.RemoveHeader {
			notice += ". The Authorization header still reaches the app"
		}
		return true, notice
	case "ipAllowList":
		return true, ""
	case "headers":
		if spec.Headers == nil || len(spec.Headers.AccessControlAllowOriginList) == 0 {
			return false, "Only the CORS settings of a headers middleware work on NGINX, and this one has none"
		}
		if !reflect.DeepEqual(corsOnly(*spec.Headers), *spec.Headers) {
			return true, "On NGINX only the CORS settings apply; the other headers are not sent"
		}
		return true, ""
	}
	return false, fmt.Sprintf("%s middlewares need Traefik and do nothing on NGINX", spec.Type)
}

func corsOnly(h vestav1alpha1.HeadersMiddleware) vestav1alpha1.HeadersMiddleware {
	return vestav1alpha1.HeadersMiddleware{
		AccessControlAllowMethods: h.AccessControlAllowMethods, AccessControlAllowHeaders: h.AccessControlAllowHeaders,
		AccessControlAllowOriginList: h.AccessControlAllowOriginList, AccessControlAllowCredentials: h.AccessControlAllowCredentials,
		AccessControlExposeHeaders: h.AccessControlExposeHeaders, AccessControlMaxAge: h.AccessControlMaxAge, AddVaryHeader: h.AddVaryHeader,
	}
}

// loadNginxMiddlewares reads an environment's middlewares and puts their credentials in
// place. An error leaves the Ingress as it was, so a hiccup never drops a protection.
func (r *VestaAppReconciler) loadNginxMiddlewares(ctx context.Context, app *vestav1alpha1.VestaApp, target targetEnv) ([]vestav1alpha1.VestaMiddleware, error) {
	var out []vestav1alpha1.VestaMiddleware
	for _, name := range resolveAppMiddlewares(app, target.Config) {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		var mw vestav1alpha1.VestaMiddleware
		err := r.Get(ctx, client.ObjectKey{Namespace: middlewareHomeNamespace, Name: name}, &mw)
		if errors.IsNotFound(err) {
			log.FromContext(ctx).Info("attached middleware does not exist", "app", app.Name, "middleware", name)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read middleware %s: %w", name, err)
		}
		if mw.Spec.Type == "basicAuth" {
			if err := r.projectNginxAuth(ctx, &mw, target.Namespace); err != nil {
				return nil, fmt.Errorf("prepare credentials of %s for NGINX: %w", name, err)
			}
		}
		out = append(out, mw)
	}
	return out, nil
}

func nginxAuthSecretName(middleware string) string {
	return projectedMiddlewareName(middleware) + "-nginx-auth"
}

// projectNginxAuth copies credentials to where NGINX looks: the app's namespace, under the
// key "auth". It is a Secret of its own because Traefik refuses one with two keys. Without
// usable credentials the copy is removed, and NGINX answers 503 until they are back.
func (r *VestaAppReconciler) projectNginxAuth(ctx context.Context, mw *vestav1alpha1.VestaMiddleware, namespace string) error {
	var htpasswd []byte
	if auth := mw.Spec.BasicAuth; auth != nil && auth.SecretName != "" {
		source := &corev1.Secret{}
		var err error
		if auth.ManagedSecret {
			source, err = managedCredentials(ctx, r, mw)
		} else {
			err = r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: auth.SecretName}, source)
		}
		switch {
		case err == nil:
			htpasswd = htpasswdFrom(source)
		case !errors.IsNotFound(err) && !stderrors.Is(err, errNotIssuedCredentials):
			return err
		}
	}

	key := client.ObjectKey{Namespace: namespace, Name: nginxAuthSecretName(mw.Name)}
	var existing corev1.Secret
	err := r.Get(ctx, key, &existing)
	if err != nil && !errors.IsNotFound(err) {
		return err
	}
	found := err == nil

	if len(htpasswd) == 0 {
		log.FromContext(ctx).Info("basic auth has no usable credentials; NGINX will refuse all requests", "middleware", mw.Name, "namespace", namespace)
		if found {
			return client.IgnoreNotFound(r.Delete(ctx, &existing))
		}
		return nil
	}
	existing.Labels = map[string]string{"app.kubernetes.io/managed-by": "vesta-operator", middlewareOfLabel: mw.Name}
	existing.Data = map[string][]byte{"auth": htpasswd}
	if found {
		return r.Update(ctx, &existing)
	}
	existing.ObjectMeta = metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace, Labels: existing.Labels}
	existing.Type = corev1.SecretTypeOpaque
	return r.Create(ctx, &existing)
}

// htpasswdFrom accepts the secrets Traefik does: a username and password, or one entry of
// htpasswd lines under any key.
func htpasswdFrom(secret *corev1.Secret) []byte {
	if secret.Type == corev1.SecretTypeBasicAuth {
		user, password := string(secret.Data["username"]), secret.Data["password"]
		if user == "" || len(password) == 0 || strings.ContainsAny(user, ":\n") {
			return nil
		}
		sum := sha1.Sum(password) //nolint:gosec // see the import
		return []byte(user + ":{SHA}" + base64.StdEncoding.EncodeToString(sum[:]) + "\n")
	}
	if v, ok := secret.Data["auth"]; ok {
		return v
	}
	if v, ok := secret.Data["users"]; ok {
		return v
	}
	if len(secret.Data) == 1 {
		for _, v := range secret.Data {
			return v
		}
	}
	return nil
}

// applyNginxMiddlewares adds the middlewares to an Ingress's annotations, alongside
// whatever the user set there. NGINX has one slot for each kind of rule, so rate limits
// and allow lists combine to the strictest, and otherwise the first in the list is used.
func applyNginxMiddlewares(ctx context.Context, middlewares []vestav1alpha1.VestaMiddleware, annotations map[string]string) {
	panelLimits := positiveInt(annotations[nginxLimitRPS]) > 0 || positiveInt(annotations[nginxLimitRPM]) > 0
	for i := range middlewares {
		name, spec := middlewares[i].Name, middlewares[i].Spec
		if active, notice := nginxSupport(spec); !active {
			log.FromContext(ctx).Info("middleware not applied on NGINX", "middleware", name, "reason", notice)
			continue
		}
		switch spec.Type {
		case "rateLimit":
			limit, _ := nginxRateLimit(spec.RateLimit)
			applyNginxRateLimit(limit, panelLimits, annotations)
		case "basicAuth":
			if annotations[nginxAuthType] != "" {
				log.FromContext(ctx).Info("NGINX supports one basic auth per app; using the first", "ignored", name)
				continue
			}
			annotations[nginxAuthType] = "basic"
			annotations[nginxAuthSecret] = nginxAuthSecretName(name)
			delete(annotations, nginxAnnotation+"auth-secret-type")
			delete(annotations, nginxAuthRealm)
			if spec.BasicAuth != nil {
				// An unexpected character here makes ingress-nginx drop the whole check.
				if realm := strings.Join(strings.Fields(nginxUnsafeRealm.ReplaceAllString(spec.BasicAuth.Realm, " ")), " "); realm != "" {
					annotations[nginxAuthRealm] = realm
				}
			}
		case "ipAllowList":
			var ranges []string
			if spec.IPAllowList != nil {
				ranges = spec.IPAllowList.SourceRange
			}
			applyNginxAllowList(ranges, annotations)
		case "headers":
			if annotations[nginxEnableCORS] == "" {
				applyNginxCORS(spec.Headers, annotations)
			}
		}
	}
}

func applyNginxAllowList(ranges []string, annotations map[string]string) {
	allowed := parseSources(ranges)
	for _, key := range []string{nginxWhitelist, nginxAllowlist} {
		if current, set := annotations[key]; set {
			allowed = intersectSources(allowed, parseSources(strings.Split(current, ",")))
		}
	}
	value := denyEveryoneSource
	if len(allowed) > 0 {
		parts := make([]string, len(allowed))
		for i, p := range allowed {
			parts[i] = p.String()
		}
		value = strings.Join(parts, ",")
	}
	// The old name is the one every version reads. Where the user set the newer one it
	// would take precedence, so it has to carry the result as well.
	annotations[nginxWhitelist] = value
	if _, set := annotations[nginxAllowlist]; set {
		annotations[nginxAllowlist] = value
	}
}

// parseSources reads CIDRs and bare addresses, leaving out what is neither.
func parseSources(ranges []string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range ranges {
		s = strings.TrimSpace(s)
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
		} else if a, err := netip.ParseAddr(s); err == nil && a.Zone() == "" {
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
		}
	}
	return out
}

func intersectSources(a, b []netip.Prefix) []netip.Prefix {
	var out []netip.Prefix
	seen := map[netip.Prefix]bool{}
	for _, x := range a {
		for _, y := range b {
			if !x.Overlaps(y) {
				continue
			}
			// Overlapping prefixes nest, so the longer one is the overlap.
			narrow := x
			if y.Bits() > x.Bits() {
				narrow = y
			}
			if !seen[narrow] {
				seen[narrow] = true
				out = append(out, narrow)
			}
		}
	}
	return out
}

// applyNginxCORS spells out every value, because what ingress-nginx assumes for a missing
// one is wider than Traefik: credentials allowed, every method, and a twenty-day cache.
func applyNginxCORS(h *vestav1alpha1.HeadersMiddleware, annotations map[string]string) {
	keep := func(values []string, valid *regexp.Regexp) []string {
		var out []string
		for _, v := range values {
			if v = strings.TrimSpace(v); valid.MatchString(v) {
				out = append(out, v)
			}
		}
		return out
	}
	origins := keep(h.AccessControlAllowOriginList, nginxCORSOrigin)
	if len(origins) == 0 {
		return
	}
	for _, o := range origins {
		if o == "*" {
			origins = []string{"*"}
			break
		}
	}
	// The fallbacks are what a browser allows without asking, so they grant nothing.
	methods := []string{"GET", "HEAD", "POST"}
	if m := keep(h.AccessControlAllowMethods, nginxMethodName); len(m) > 0 {
		methods = m
	} else if hasStar(h.AccessControlAllowMethods) {
		methods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}
	}
	headers := []string{"Accept"}
	if n := keep(h.AccessControlAllowHeaders, nginxHeaderName); len(n) > 0 {
		headers = n
	} else if hasStar(h.AccessControlAllowHeaders) {
		headers = nil // NGINX has no wildcard; its own list covers the usual ones
	}
	maxAge := h.AccessControlMaxAge
	if maxAge <= 0 {
		maxAge = 5 // what browsers use when the header is missing
	}

	annotations[nginxEnableCORS] = "true"
	annotations[nginxCORSPrefix+"allow-origin"] = strings.Join(origins, ",")
	annotations[nginxCORSPrefix+"allow-methods"] = strings.Join(methods, ", ")
	annotations[nginxCORSPrefix+"allow-credentials"] = strconv.FormatBool(h.AccessControlAllowCredentials)
	annotations[nginxCORSPrefix+"max-age"] = strconv.FormatInt(maxAge, 10)
	if headers != nil {
		annotations[nginxCORSPrefix+"allow-headers"] = strings.Join(headers, ", ")
	}
	if exposed := keep(h.AccessControlExposeHeaders, nginxHeaderName); len(exposed) > 0 {
		annotations[nginxCORSPrefix+"expose-headers"] = strings.Join(exposed, ", ")
	}
}

func hasStar(values []string) bool {
	for _, v := range values {
		if strings.TrimSpace(v) == "*" {
			return true
		}
	}
	return false
}

// logNewNginxRules records when an app starts being protected. Middlewares attached while
// NGINX ignored them take effect on an upgrade, and somebody suddenly asked for a password
// needs a line that says why.
func logNewNginxRules(ctx context.Context, app, env string, before, after map[string]string) {
	for key, rule := range map[string]string{nginxAuthType: "basic auth", nginxWhitelist: "IP allow list", nginxEnableCORS: "CORS",
		nginxLimitRPS: "rate limit", nginxLimitRPM: "rate limit"} {
		if before[key] == "" && after[key] != "" {
			log.FromContext(ctx).Info("now enforced on NGINX", "app", app, "environment", env, "rule", rule)
		}
	}
}
