package handlers

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/k8s"
)

func platformHandler(t *testing.T, objects ...runtime.Object) (*Handler, func(method, path, body string) *httptest.ResponseRecorder) {
	t.Helper()
	h := newEnvHandler(t)
	lists := map[schema.GroupVersionResource]string{
		k8s.VestaConfigGVR: "VestaConfigList", k8s.VestaAppGVR: "VestaAppList", k8s.VestaAddonGVR: "VestaAddonList",
		k8s.VestaSecretGVR: "VestaSecretList", k8s.IngressGVR: "IngressList", k8s.IngressClassGVR: "IngressClassList",
		k8s.ClusterIssuerGVR: "ClusterIssuerList",
	}
	h.K8s.Dynamic = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, objects...)
	h.K8s.Clientset = k8sfake.NewSimpleClientset(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "vesta-ui", Namespace: "vesta-system",
			Labels:      map[string]string{"app.kubernetes.io/part-of": "vesta", "app.kubernetes.io/component": "ui", "app.kubernetes.io/managed-by": "Helm"},
			Annotations: map[string]string{"meta.helm.sh/release-name": "vesta", "meta.helm.sh/release-namespace": "vesta-system", "other": "x"}}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "traefik", Namespace: "kube-system"},
			Spec:   corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer, Ports: []corev1.ServicePort{{Port: 80}, {Port: 443}}},
			Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{Ingress: []corev1.LoadBalancerIngress{{IP: "203.0.113.7"}}}}},
	)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "admin") })
	r.GET("/platform", h.GetPlatformSettings)
	r.PUT("/platform", h.SetPlatformSettings)
	r.GET("/pod-sizes", h.ListPodSizes)
	r.GET("/domain", h.GetUIDomain)
	r.PUT("/domain", h.UpdateUIDomain)
	return h, func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
}

func cluster(kind, group, name string, annotations, spec obj) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: obj{"apiVersion": group, "kind": kind,
		"metadata": obj{"name": name, "annotations": annotations}, "spec": spec}}
}

func vestaConfigWith(spec obj) *unstructured.Unstructured {
	return cluster("VestaConfig", "kubernetes.getvesta.sh/v1alpha1", "vesta", nil, spec)
}

func class(name string) *unstructured.Unstructured {
	return cluster("IngressClass", "networking.k8s.io/v1", name, nil, obj{})
}

func liveConfig(t *testing.T, h *Handler) *unstructured.Unstructured {
	t.Helper()
	o, err := h.vestaConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestPlatformSettingsAreSavedAndMarked(t *testing.T) {
	registry := func(name, scope string) *unstructured.Unstructured {
		return resource("VestaSecret", name, obj{"kubernetes.getvesta.sh/type": "registry"}, obj{"scope": scope, "project": "shop"})
	}
	h, do := platformHandler(t, vestaConfigWith(obj{"domain": "old.example.com", "ingressClassName": "traefik",
		"registry": obj{"build": obj{"url": "r.example.com"}, "globalImagePullSecrets": []interface{}{obj{"name": "from-helm"}}}}),
		class("traefik"), class("nginx"), registry("ghcr", "global"), registry("mine", "project"))

	expect(t, do("PUT", "/platform", `{"domain":" Apps.Example.com ","domainTemplate":"{{app}}-{{env}}.{{domain}}","ingressClassName":""}`), 200, "saved")
	expect(t, do("PUT", "/platform", `{"registryCredentials":["from-helm","ghcr"]}`), 200, "saved")
	cfg := liveConfig(t, h)
	if got := cfg.GetAnnotations()[setInUIAnnotation]; got != "domain,domainTemplate,globalImagePullSecrets,ingressClassName" {
		t.Errorf("marked %q", got)
	}
	spec, _ := json.Marshal(cfg.Object["spec"])
	// The other half of registry is untouched, and an emptied field is gone, not blank.
	if want := `{"domain":"apps.example.com","domainTemplate":"{{app}}-{{env}}.{{domain}}","registry":{"build":{"url":"r.example.com"},"globalImagePullSecrets":[{"name":"from-helm"},{"name":"ghcr"}]}}`; string(spec) != want {
		t.Errorf("spec = %s", spec)
	}

	for body, want := range map[string]string{
		`{}`: "nothing to set", `{"domain":"localhost"}`: "not a valid domain", `{"domain":""}`: "not a valid domain",
		`{"domainTemplate":"{{app}}.{{domain}}"}`: "both {{app}} and {{env}}", `{"domainTemplate":"{{app}}_{{env}}.{{domain}}"}`: "not a valid hostname",
		`{"domainTemplate":"{{app}}-{{env}}.{{dmain}}"}`: "not a valid hostname", `{"ingressClassName":"haproxy"}`: "no ingress class",
		`{"httpsRedirect":"yes"}`: "middleware or none", `{"prometheusUrl":"prometheus:9090"}`: "must look like",
		`{"registryCredentials":["nope"]}`: "no registry credential", `{"registryCredentials":["mine"]}`: "belongs to one project",
	} {
		expect(t, do("PUT", "/platform", body), 400, want)
	}
}

func TestPodSizes(t *testing.T) {
	size := func(name, cpu, mem, cpuLimit, memLimit string) string {
		b, _ := json.Marshal(podSize{name, cpu, mem, cpuLimit, memLimit})
		return string(b)
	}
	small, big := size("small", "250m", "256Mi", "500m", "512Mi"), size("big", "1", "1Gi", "2", "2Gi")
	h, do := platformHandler(t, vestaConfigWith(obj{"domain": "x.example.com"}),
		resource("VestaApp", "web", obj{}, obj{"environments": []interface{}{obj{"name": "prod", "resources": obj{"size": "small"}}}}),
		resource("VestaApp", "odd", obj{}, obj{"resources": obj{"size": "long-gone"}}),
		resource("VestaAddon", "db", obj{}, obj{"size": "medium"}))
	put := func(sizes ...string) *httptest.ResponseRecorder {
		return do("PUT", "/platform", `{"podSizes":[`+strings.Join(sizes, ",")+`]}`)
	}
	expect(t, put(big), 409, "medium is used by add-on db")
	expect(t, put(big, size("medium", "1", "1Gi", "1", "1Gi")), 409, "small is used by web")
	// An app on a size that was never offered must not block changes to the rest.
	expect(t, put(small, size("medium", "1", "1Gi", "1", "1Gi")), 200, "saved")
	if list, _, _ := unstructured.NestedSlice(liveConfig(t, h).Object, "spec", "podSizeList"); len(list) != 2 {
		t.Errorf("sizes = %v", list)
	}
	expect(t, do("GET", "/pod-sizes", ""), 200, `"total":2`)
	expect(t, put(), 400, "at least one")
	for want, bad := range map[string]string{
		"lowercase": size("Big One", "1", "1Gi", "1", "1Gi"), "amounts such as": size("a", "lots", "1Gi", "1", "1Gi"),
		"below what it reserves": size("a", "2", "1Gi", "1", "1Gi"), "did you mean 512Mi": size("a", "1", "512", "1", "512"),
		"two sizes": small,
	} {
		expect(t, put(small, bad), 400, want)
	}
}

func TestGeneratedHostnamesNamesWhatAPatternMoves(t *testing.T) {
	app := func(name string, ingress obj, envs ...interface{}) unstructured.Unstructured {
		spec := obj{"environments": envs}
		if ingress != nil {
			spec["ingress"] = ingress
		}
		return *resource("VestaApp", name, obj{}, spec)
	}
	got := appsWithoutOwnHostname([]unstructured.Unstructured{
		app("web", obj{"domain": "web.example.com"}, obj{"name": "dev"}, obj{"name": "prod", "ingress": obj{"domain": "shop.com"}}),
		app("api", nil, obj{"name": "dev", "ingress": obj{"clusterIssuer": "le"}}, obj{"name": "prod", "ingress": obj{"domains": []interface{}{"a.com"}}}),
		app("worker", nil, obj{"name": "dev"}),
	})
	if strings.Join(got, ", ") != "api (dev), web (dev)" {
		t.Errorf("got %v", got)
	}
}

func TestDashboardDomainIsCreatedWithoutHelm(t *testing.T) {
	issuer := cluster("ClusterIssuer", "cert-manager.io/v1", "le", nil, obj{})
	h, do := platformHandler(t, vestaConfigWith(obj{"domain": "x.example.com"}), class("traefik"), issuer)
	expect(t, do("GET", "/domain", ""), 200, `"addresses":["203.0.113.7"]`)
	expect(t, do("PUT", "/domain", `{"host":"vesta.example.com","tls":true}`), 400, "no certificate issuer yet")
	expect(t, do("PUT", "/domain", `{"host":"vesta.example.com","tls":true,"clusterIssuer":"nope"}`), 400, "no certificate issuer named")
	expect(t, do("PUT", "/domain", `{"host":"vesta.example.com","tls":true,"clusterIssuer":"le"}`), 200, `"url":"https://vesta.example.com"`)

	ing, err := h.findUIIngress(context.Background())
	if err != nil || ing == nil {
		t.Fatalf("no ingress: %v", err)
	}
	if ing.GetName() != "vesta-ui" || ing.GetLabels()["app.kubernetes.io/managed-by"] != "Helm" {
		t.Errorf("%s %v", ing.GetName(), ing.GetLabels())
	}
	for key, want := range map[string]string{"meta.helm.sh/release-name": "vesta", "cert-manager.io/cluster-issuer": "le",
		setInUIAnnotation: "domain", "nginx.ingress.kubernetes.io/proxy-body-size": "64m", "other": ""} {
		if got := ing.GetAnnotations()[key]; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if got := readIngressSettings(ing); got != (UIDomainSettings{"vesta.example.com", true, "le", "traefik"}) {
		t.Errorf("got %+v", got)
	}

	expect(t, do("PUT", "/domain", `{"host":"new.example.com","tls":false}`), 200, `"url":"http://new.example.com"`)
	ing, _ = h.findUIIngress(context.Background())
	if got := readIngressSettings(ing); got != (UIDomainSettings{"new.example.com", false, "", "traefik"}) {
		t.Errorf("got %+v", got)
	}
}

func TestDashboardDomainNeedsAnIngressController(t *testing.T) {
	_, do := platformHandler(t, vestaConfigWith(obj{"domain": "x.example.com"}))
	expect(t, do("PUT", "/domain", `{"host":"vesta.example.com"}`), 400, "no ingress controller")
	_, do = platformHandler(t, vestaConfigWith(obj{"domain": "x.example.com"}), class("a"), class("b"))
	expect(t, do("PUT", "/domain", `{"host":"vesta.example.com"}`), 400, "choose which")
	_, do = platformHandler(t, vestaConfigWith(obj{"domain": "x.example.com", "ingressClassName": "b"}), class("a"), class("b"))
	expect(t, do("PUT", "/domain", `{"host":"vesta.example.com"}`), 200, `"ingressClassName":"b"`)
}
