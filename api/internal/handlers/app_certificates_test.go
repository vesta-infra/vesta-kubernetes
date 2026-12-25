package handlers

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/k8s"
)

func tlsSecret(t *testing.T, expires time.Time, hosts ...string) *corev1.Secret {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: hosts, NotBefore: expires.Add(-90 * 24 * time.Hour), NotAfter: expires}
	ca := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{Organization: []string{"Let's Encrypt"}}}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "web-dev-tls", Namespace: "shop-dev"},
		Data: map[string][]byte{"tls.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), "tls.key": []byte("PRIVATE")}}
}

func clusterObj(api, kind, namespace, name string, fields obj) *unstructured.Unstructured {
	meta := obj{"name": name}
	if namespace != "" {
		meta["namespace"] = namespace
	}
	o := obj{"apiVersion": api, "kind": kind, "metadata": meta}
	for k, v := range fields {
		o[k] = v
	}
	return &unstructured.Unstructured{Object: o}
}

func certRequest(status obj) *unstructured.Unstructured {
	return clusterObj("cert-manager.io/v1", "Certificate", "shop-dev", "web-dev-tls", obj{"spec": obj{"secretName": "web-dev-tls"}, "status": status})
}

func conditions(kv ...string) []interface{} {
	var out []interface{}
	for i := 0; i < len(kv); i += 3 {
		out = append(out, obj{"type": kv[i], "status": kv[i+1], "message": kv[i+2]})
	}
	return out
}

func certificateHandler(issuer string, secret *corev1.Secret, objects ...runtime.Object) *Handler {
	app := clusterObj("kubernetes.getvesta.sh/v1alpha1", "VestaApp", "vesta-system", "web", obj{"spec": obj{"project": "shop",
		"environments": []interface{}{obj{"name": "dev", "ingress": obj{"tls": true}}, obj{"name": "plain"}}}})
	ing := clusterObj("networking.k8s.io/v1", "Ingress", "shop-dev", "web", obj{"spec": obj{
		"tls": []interface{}{obj{"hosts": []interface{}{"a.test"}, "secretName": "web-dev-tls"}}}})
	if issuer != "" {
		ing.SetAnnotations(map[string]string{ClusterIssuerAnnotation: issuer})
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.VestaAppGVR: "VestaAppList", k8s.IngressGVR: "IngressList", k8s.CertificateGVR: "CertificateList",
		k8s.ChallengeGVR: "ChallengeList", k8s.ClusterIssuerGVR: "ClusterIssuerList", k8s.CRDGVR: "CustomResourceDefinitionList",
	}, append(objects, app, ing)...)
	clientset := fake.NewSimpleClientset()
	if secret != nil {
		clientset = fake.NewSimpleClientset(secret)
	}
	return &Handler{K8s: &k8s.Client{Dynamic: dyn, Clientset: clientset}}
}

func certificatesOf(t *testing.T, issuer string, secret *corev1.Secret, objects ...runtime.Object) (appCertificate, string) {
	t.Helper()
	h := certificateHandler(issuer, secret, objects...)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/apps/:appId/certificates", h.GetAppCertificates)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/apps/web/certificates", nil))
	var body struct{ Items []appCertificate }
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Items) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return body.Items[0], w.Body.String()
}

func TestCertificateStates(t *testing.T) {
	days := func(n int) time.Time { return time.Now().Add(time.Duration(n) * 24 * time.Hour) }
	crd := clusterObj("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "clusterissuers.cert-manager.io", nil)
	issuer := clusterObj("cert-manager.io/v1", "ClusterIssuer", "", "le", nil)
	ready := certRequest(obj{"conditions": conditions("Ready", "True", "")})
	waiting := certRequest(obj{"conditions": conditions("Ready", "False", "Secret does not exist", "Issuing", "True", "Issuing certificate")})
	failed := certRequest(obj{"lastFailureTime": "2026-12-24T10:00:00Z",
		"conditions": conditions("Ready", "False", "Secret does not exist", "Issuing", "False", "The order is invalid")})
	challenge := clusterObj("acme.cert-manager.io/v1", "Challenge", "shop-dev", "c1", obj{
		"spec": obj{"dnsName": "a.test"}, "status": obj{"reason": "no such host"}})

	for name, tc := range map[string]struct {
		issuer  string
		secret  *corev1.Secret
		objects []runtime.Object
		state   string
		message string
	}{
		"issued":                     {"le", tlsSecret(t, days(60), "a.test"), []runtime.Object{ready}, certIssued, ""},
		"supplied by the user":       {"", tlsSecret(t, days(60), "*.test"), nil, certIssued, ""},
		"supplied, running out":      {"", tlsSecret(t, days(5), "a.test"), nil, certExpiring, "Replace it"},
		"renewal failing":            {"le", tlsSecret(t, days(5), "a.test"), []runtime.Object{failed}, certExpiring, "order is invalid"},
		"expired":                    {"", tlsSecret(t, days(-1), "a.test"), nil, certExpired, "expired"},
		"other host, being replaced": {"le", tlsSecret(t, days(60), "old.test"), []runtime.Object{waiting}, certPending, "does not cover a.test"},
		"other host, supplied":       {"", tlsSecret(t, days(60), "old.test"), nil, certFailed, "does not cover a.test"},
		"requested":                  {"le", nil, []runtime.Object{waiting}, certPending, "Issuing certificate"},
		"domain check stuck":         {"le", nil, []runtime.Object{waiting, challenge}, certPending, "a.test: no such host"},
		"attempt failed":             {"le", nil, []runtime.Object{failed}, certFailed, "order is invalid"},
		"no provider":                {"", nil, nil, certFailed, "No SSL provider"},
		"cert-manager missing":       {"le", nil, nil, certFailed, "not installed"},
		"provider missing":           {"le", nil, []runtime.Object{crd}, certFailed, `"le" does not exist`},
		"not picked up yet":          {"le", nil, []runtime.Object{crd, issuer}, certPending, "Waiting for cert-manager"},
	} {
		t.Run(name, func(t *testing.T) {
			got, body := certificatesOf(t, tc.issuer, tc.secret, tc.objects...)
			if got.State != tc.state || !strings.Contains(got.Message, tc.message) || (tc.message == "" && got.Message != "") {
				t.Errorf("%s: %s", got.State, got.Message)
			}
			if tc.secret != nil && (got.ExpiresAt == "" || got.Issuer != "Let's Encrypt") {
				t.Errorf("details missing: %+v", got)
			}
			if strings.Contains(body, "PRIVATE") {
				t.Error("the private key leaked")
			}
		})
	}
}

func TestListCertificatesForTheMonitor(t *testing.T) {
	certificatePause = 0
	expires := time.Now().Add(5 * 24 * time.Hour).Truncate(time.Second)
	got, err := certificateHandler("", tlsSecret(t, expires, "a.test")).ListCertificates(context.Background())
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
	c := got[0]
	if c.Project != "shop" || c.App != "web" || c.Environment != "dev" || c.Secret != "web-dev-tls" ||
		c.State != certExpiring || !c.ExpiresAt.Equal(expires) || len(c.Hosts) != 1 {
		t.Errorf("%+v", c)
	}
}
