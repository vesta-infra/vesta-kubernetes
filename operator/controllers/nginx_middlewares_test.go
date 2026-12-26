package controllers

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

func mwObj(name string, spec vestav1alpha1.VestaMiddlewareSpec) *vestav1alpha1.VestaMiddleware {
	return &vestav1alpha1.VestaMiddleware{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: middlewareHomeNamespace}, Spec: spec}
}

func secretObj(ns, name string, kind corev1.SecretType, data map[string]string) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Type: kind, Data: map[string][]byte{}}
	for k, v := range data {
		s.Data[k] = []byte(v)
	}
	return s
}

func TestBasicAuthOnNginx(t *testing.T) {
	gate := func(managed bool, realm string) *vestav1alpha1.VestaMiddleware {
		return mwObj("gate", vestav1alpha1.VestaMiddlewareSpec{Type: "basicAuth",
			BasicAuth: &vestav1alpha1.BasicAuthMiddleware{SecretName: "creds", ManagedSecret: managed, Realm: realm}})
	}
	copied := func(r *VestaAppReconciler) string {
		var s corev1.Secret
		if r.Get(context.Background(), client.ObjectKey{Namespace: "shop-dev", Name: "vmw-gate-nginx-auth"}, &s) != nil {
			return ""
		}
		if len(s.Data) != 1 || s.Labels[middlewareOfLabel] != "gate" {
			t.Errorf("unexpected copy: %+v", s)
		}
		return string(s.Data["auth"])
	}
	for name, tc := range map[string]struct {
		mw     *vestav1alpha1.VestaMiddleware
		secret *corev1.Secret
		want   string
	}{
		"managed by Vesta":      {gate(true, ""), secretObj(middlewareHomeNamespace, "creds", corev1.SecretTypeOpaque, map[string]string{"users": "a:h"}), "a:h"},
		"the user's own":        {gate(false, ""), secretObj("shop-dev", "creds", corev1.SecretTypeOpaque, map[string]string{"whatever": "b:h"}), "b:h"},
		"username and password": {gate(false, ""), secretObj("shop-dev", "creds", corev1.SecretTypeBasicAuth, map[string]string{"username": "c", "password": "password"}), "c:{SHA}W6ph5Mm5Pz8GgiULbPgzG37mj9g=\n"},
		"ambiguous":             {gate(false, ""), secretObj("shop-dev", "creds", corev1.SecretTypeOpaque, map[string]string{"x": "1", "y": "2"}), ""},
		"missing":               {gate(true, ""), nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			objs := []client.Object{tc.mw}
			if tc.secret != nil {
				objs = append(objs, tc.secret)
			}
			r := reconcilerWith(objs...)
			app, target := limitedApp("nginx", nil, "gate")
			ann := applyIngress(t, r, app, target)
			// Even without credentials: naming a secret that is not there makes NGINX refuse.
			if ann[nginxAuthType] != "basic" || ann[nginxAuthSecret] != "vmw-gate-nginx-auth" {
				t.Errorf("left open: %v", ann)
			}
			if got := copied(r); got != tc.want {
				t.Errorf("credentials %q", got)
			}
			if tc.secret == nil || tc.want == "" {
				return
			}
			// Credentials that go away take the copy with them.
			if err := r.Delete(context.Background(), tc.secret); err != nil {
				t.Fatal(err)
			}
			applyIngress(t, r, app, target)
			if got := copied(r); got != "" {
				t.Errorf("stale credentials kept: %q", got)
			}
		})
	}

	// ingress-nginx drops the whole check over a realm it does not like.
	r := reconcilerWith(gate(true, `Staging "$host" (beta)`))
	app, target := limitedApp("nginx", nil, "gate")
	if got := applyIngress(t, r, app, target)[nginxAuthRealm]; got != "Staging host beta" {
		t.Errorf("realm %q", got)
	}
}

func TestIPAllowListOnNginx(t *testing.T) {
	list := func(name string, ranges ...string) client.Object {
		return mwObj(name, vestav1alpha1.VestaMiddlewareSpec{Type: "ipAllowList", IPAllowList: &vestav1alpha1.IPAllowListMiddleware{SourceRange: ranges}})
	}
	objs := []client.Object{list("office", "10.0.0.0/8", "203.0.113.7", "2001:db8::/32"), list("vpn", "10.1.0.0/16", "10.2.0.0/16"),
		list("elsewhere", "192.0.2.0/24"), list("typo", "10.0.0.0/99", "nonsense")}
	for name, tc := range map[string]struct {
		own      map[string]string
		attached []string
		want     string
	}{
		"one":                      {nil, []string{"office"}, "10.0.0.0/8,203.0.113.7/32,2001:db8::/32"},
		"both must allow":          {nil, []string{"office", "vpn"}, "10.1.0.0/16,10.2.0.0/16"},
		"order does not matter":    {nil, []string{"vpn", "office"}, "10.1.0.0/16,10.2.0.0/16"},
		"nothing in common":        {nil, []string{"office", "elsewhere"}, denyEveryoneSource},
		"nothing valid":            {nil, []string{"typo"}, denyEveryoneSource},
		"with the user's own":      {map[string]string{nginxWhitelist: "10.1.2.3, 8.8.8.8"}, []string{"office"}, "10.1.2.3/32"},
		"user's under either name": {map[string]string{nginxAllowlist: "10.1.2.3"}, []string{"office"}, "10.1.2.3/32"},
	} {
		t.Run(name, func(t *testing.T) {
			app, target := limitedApp("nginx", tc.own, tc.attached...)
			ann := applyIngress(t, reconcilerWith(objs...), app, target)
			if ann[nginxWhitelist] != tc.want {
				t.Errorf("got %s", ann[nginxWhitelist])
			}
			if _, set := tc.own[nginxAllowlist]; set && ann[nginxAllowlist] != tc.want {
				t.Errorf("the newer name wins, and still says %s", ann[nginxAllowlist])
			}
		})
	}
}

func TestCORSOnNginx(t *testing.T) {
	cors := func(h vestav1alpha1.HeadersMiddleware) map[string]string {
		app, target := limitedApp("nginx", nil, "cors")
		ann := applyIngress(t, reconcilerWith(mwObj("cors", vestav1alpha1.VestaMiddlewareSpec{Type: "headers", Headers: &h})), app, target)
		out := map[string]string{}
		for k, v := range ann {
			if strings.Contains(k, "cors") {
				out[strings.TrimPrefix(k, nginxAnnotation)] = v
			}
		}
		return out
	}
	got := cors(vestav1alpha1.HeadersMiddleware{AccessControlAllowOriginList: []string{"https://a.test", "https://*.b.test"},
		AccessControlAllowMethods: []string{"GET", "PUT"}, AccessControlAllowHeaders: []string{"Authorization", "bad;header"},
		AccessControlAllowCredentials: true, AccessControlMaxAge: 600, AccessControlExposeHeaders: []string{"X-Total"}})
	for k, want := range map[string]string{"enable-cors": "true", "cors-allow-origin": "https://a.test,https://*.b.test", "cors-allow-methods": "GET, PUT",
		"cors-allow-headers": "Authorization", "cors-allow-credentials": "true", "cors-max-age": "600", "cors-expose-headers": "X-Total"} {
		if got[k] != want {
			t.Errorf("%s = %q", k, got[k])
		}
	}
	// Only an origin: nothing wider than Traefik would allow.
	got = cors(vestav1alpha1.HeadersMiddleware{AccessControlAllowOriginList: []string{"https://a.test"}})
	if got["cors-allow-credentials"] != "false" || got["cors-allow-methods"] != "GET, HEAD, POST" || got["cors-allow-headers"] != "Accept" || got["cors-max-age"] != "5" {
		t.Errorf("defaults: %v", got)
	}
	if got = cors(vestav1alpha1.HeadersMiddleware{AccessControlAllowOriginList: []string{"https://a.test/path"}}); len(got) != 0 {
		t.Errorf("an origin NGINX would reject: %v", got)
	}
}

func TestNginxRulesStayOffTraefikAndUserSettingsSurvive(t *testing.T) {
	gate := mwObj("gate", vestav1alpha1.VestaMiddlewareSpec{Type: "basicAuth", BasicAuth: &vestav1alpha1.BasicAuthMiddleware{SecretName: "creds"}})
	app, target := limitedApp("traefik", nil, "gate")
	if ann := applyIngress(t, reconcilerWith(gate), app, target); ann[nginxAuthType] != "" {
		t.Errorf("on Traefik: %v", ann)
	}
	app, target = limitedApp("nginx", map[string]string{nginxAuthType: "basic", nginxAuthSecret: "mine"}, "gate")
	if ann := applyIngress(t, reconcilerWith(gate), app, target); ann[nginxAuthSecret] != "mine" {
		t.Errorf("replaced the user's own auth: %v", ann)
	}
}

func TestNginxSupportNotices(t *testing.T) {
	h := func(m vestav1alpha1.HeadersMiddleware) vestav1alpha1.VestaMiddlewareSpec {
		return vestav1alpha1.VestaMiddlewareSpec{Type: "headers", Headers: &m}
	}
	for name, tc := range map[string]struct {
		spec   vestav1alpha1.VestaMiddlewareSpec
		active bool
		notice string
	}{
		"allow list":    {vestav1alpha1.VestaMiddlewareSpec{Type: "ipAllowList"}, true, ""},
		"cors only":     {h(vestav1alpha1.HeadersMiddleware{AccessControlAllowOriginList: []string{"*"}}), true, ""},
		"cors and more": {h(vestav1alpha1.HeadersMiddleware{AccessControlAllowOriginList: []string{"*"}, FrameDeny: true}), true, "only the CORS"},
		"no cors":       {h(vestav1alpha1.HeadersMiddleware{FrameDeny: true}), false, "has none"},
		"compress":      {vestav1alpha1.VestaMiddlewareSpec{Type: "compress"}, false, "need Traefik"},
	} {
		if active, notice := nginxSupport(tc.spec); active != tc.active || !strings.Contains(notice, tc.notice) || (tc.notice == "") != (notice == "") {
			t.Errorf("%s: %v %q", name, active, notice)
		}
	}
}
