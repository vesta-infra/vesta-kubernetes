package controllers

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

func limitedApp(class string, annotations map[string]string, middlewares ...string) (*vestav1alpha1.VestaApp, targetEnv) {
	app := &vestav1alpha1.VestaApp{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: middlewareHomeNamespace}}
	app.Spec.Project = "shop"
	app.Spec.Runtime.Port = 80
	app.Spec.Ingress = &vestav1alpha1.IngressConfig{IngressClassName: class}
	env := vestav1alpha1.AppEnvironmentConfig{Name: "dev", Ingress: &vestav1alpha1.IngressOverride{
		Domains: []string{"a.test"}, Annotations: annotations, Middlewares: &middlewares}}
	app.Spec.Environments = []vestav1alpha1.AppEnvironmentConfig{env}
	return app, targetEnv{Namespace: "shop-dev", Config: env}
}

func rateLimitObj(name string, rl vestav1alpha1.RateLimitMiddleware) *vestav1alpha1.VestaMiddleware {
	return &vestav1alpha1.VestaMiddleware{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: middlewareHomeNamespace},
		Spec: vestav1alpha1.VestaMiddlewareSpec{Type: "rateLimit", RateLimit: &rl}}
}

// applyIngress runs the steps Reconcile runs for an environment's routing.
func applyIngress(t *testing.T, r *VestaAppReconciler, app *vestav1alpha1.VestaApp, target targetEnv) map[string]string {
	t.Helper()
	ctx := context.Background()
	if err := r.reconcileRateLimitMiddlewares(ctx, app, target); err != nil {
		t.Fatal(err)
	}
	if err := r.reconcileIngress(ctx, app, target); err != nil {
		t.Fatal(err)
	}
	r.deleteUnusedRateLimitMiddlewares(ctx, app, target)
	var ing networkingv1.Ingress
	if err := r.Get(ctx, client.ObjectKey{Namespace: "shop-dev", Name: "web"}, &ing); err != nil {
		t.Fatal(err)
	}
	return ing.Annotations
}

func traefikSpec(t *testing.T, r *VestaAppReconciler, name string) string {
	t.Helper()
	mw := &unstructured.Unstructured{}
	mw.SetGroupVersionKind(traefikMiddlewareGVK())
	if err := r.Get(context.Background(), client.ObjectKey{Namespace: "shop-dev", Name: name}, mw); err != nil {
		return ""
	}
	b, _ := json.Marshal(mw.Object["spec"])
	return string(b)
}

const routerMiddlewares = "traefik.ingress.kubernetes.io/router.middlewares"

func TestPanelLimitsAreEnforcedOnTraefik(t *testing.T) {
	app, target := limitedApp("traefik", map[string]string{
		nginxLimitRPS: "5", nginxLimitConnections: "3", rateLimitProxiesAnnotation: "1"}, "office")
	r := reconcilerWith()

	ann := applyIngress(t, r, app, target)
	want := "shop-dev-web-limit-rps@kubernetescrd,shop-dev-web-limit-connections@kubernetescrd,shop-dev-vmw-office@kubernetescrd"
	if ann[routerMiddlewares] != want {
		t.Errorf("router uses %s", ann[routerMiddlewares])
	}
	if got := traefikSpec(t, r, "web-limit-rps"); got != `{"rateLimit":{"average":5,"burst":25,"period":"1s","sourceCriterion":{"ipStrategy":{"depth":1}}}}` {
		t.Errorf("rps: %s", got)
	}
	if got := traefikSpec(t, r, "web-limit-connections"); got != `{"inFlightReq":{"amount":3,"sourceCriterion":{"ipStrategy":{"depth":1}}}}` {
		t.Errorf("connections: %s", got)
	}

	// Changing and removing limits follows through, reference and object both.
	app, target = limitedApp("traefik", map[string]string{nginxLimitRPM: "60", rateLimitProxiesAnnotation: "0"})
	ann = applyIngress(t, r, app, target)
	if ann[routerMiddlewares] != "shop-dev-web-limit-rpm@kubernetescrd" || traefikSpec(t, r, "web-limit-rps") != "" {
		t.Errorf("after the change: %s, old: %q", ann[routerMiddlewares], traefikSpec(t, r, "web-limit-rps"))
	}
	app, target = limitedApp("traefik", nil)
	if ann = applyIngress(t, r, app, target); ann[routerMiddlewares] != "" || traefikSpec(t, r, "web-limit-rpm") != "" {
		t.Errorf("after removal: %s", ann[routerMiddlewares])
	}
}

// Limits saved while Traefik ignored them must not start rejecting visitors on upgrade.
func TestLimitsSavedBeforeTraefikSupportStayOff(t *testing.T) {
	app, target := limitedApp("traefik", map[string]string{nginxLimitRPS: "5"})
	r := reconcilerWith()
	if ann := applyIngress(t, r, app, target); ann[routerMiddlewares] != "" || traefikSpec(t, r, "web-limit-rps") != "" {
		t.Errorf("enforced: %v", ann)
	}
}

func TestRateLimitMiddlewareAppliesOnNginx(t *testing.T) {
	objs := []client.Object{
		rateLimitObj("ten", vestav1alpha1.RateLimitMiddleware{Average: 10, Burst: 25}),
		rateLimitObj("two", vestav1alpha1.RateLimitMiddleware{Average: 2, Burst: 2}),
		rateLimitObj("slow", vestav1alpha1.RateLimitMiddleware{Average: 90, Period: "1m"}),
		rateLimitObj("by-host", vestav1alpha1.RateLimitMiddleware{Average: 1, SourceCriterion: &vestav1alpha1.RateLimitSourceCriterion{RequestHost: true}}),
	}
	for name, tc := range map[string]struct {
		panel              map[string]string
		attached           []string
		rps, rpm, multiple string
	}{
		"one":                    {nil, []string{"ten"}, "10", "", "3"},
		"strictest of two":       {nil, []string{"ten", "two"}, "2", "", "1"},
		"per minute":             {nil, []string{"slow"}, "", "90", "1"},
		"panel stricter":         {map[string]string{nginxLimitRPS: "4"}, []string{"ten"}, "4", "", ""},
		"panel looser":           {map[string]string{nginxLimitRPS: "50"}, []string{"ten"}, "10", "", ""},
		"unsupported or missing": {nil, []string{"by-host", "gone"}, "", "", ""},
		"panel works on its own": {map[string]string{nginxLimitRPS: "4"}, nil, "4", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			app, target := limitedApp("nginx", tc.panel, tc.attached...)
			ann := applyIngress(t, reconcilerWith(objs...), app, target)
			if ann[nginxLimitRPS] != tc.rps || ann[nginxLimitRPM] != tc.rpm || ann[nginxLimitBurst] != tc.multiple {
				t.Errorf("rps %q rpm %q burst %q", ann[nginxLimitRPS], ann[nginxLimitRPM], ann[nginxLimitBurst])
			}
			if _, changed := app.Spec.Environments[0].Ingress.Annotations[nginxLimitBurst]; changed {
				t.Error("the app's own settings were modified")
			}
		})
	}
}

func TestCompiledSourceCriterionUsesTraefiksShape(t *testing.T) {
	compile := func(src *vestav1alpha1.RateLimitSourceCriterion) string {
		out, err := compileRateLimit(&vestav1alpha1.RateLimitMiddleware{Average: 5, SourceCriterion: src})
		if err != nil {
			return err.Error()
		}
		b, _ := json.Marshal(out)
		return string(b)
	}
	for want, src := range map[string]*vestav1alpha1.RateLimitSourceCriterion{
		`{"rateLimit":{"average":5}}`: {},
		`{"rateLimit":{"average":5,"sourceCriterion":{"ipStrategy":{"depth":2}}}}`:        {IPDepth: 2},
		`{"rateLimit":{"average":5,"sourceCriterion":{"requestHeaderName":"X-Api-Key"}}}`: {RequestHeaderName: "X-Api-Key"},
	} {
		if got := compile(src); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	if got := compile(&vestav1alpha1.RateLimitSourceCriterion{IPDepth: 1, RequestHost: true}); !strings.Contains(got, "takes one of") {
		t.Errorf("two criteria: %s", got)
	}
}
