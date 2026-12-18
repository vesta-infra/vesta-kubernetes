package services

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func cpanelSpec() ProviderSpec {
	return ProviderSpec{
		Name: "cp", Kind: KindLetsEncrypt, Email: "ops@example.com",
		DNSProvider:    DNSCPanel,
		DNSConfig:      map[string]string{"cpanelUrl": "https://cpanel.example.com:2083/", "username": "acct", "groupName": "acme.example.com"},
		DNSCredentials: map[string]string{"apiToken": "TOKEN"},
	}
}

func TestBuildClusterIssuerCPanelWebhook(t *testing.T) {
	obj := newService().BuildClusterIssuer(cpanelSpec())
	solvers := nested(t, obj, "spec", "acme", "solvers").([]interface{})
	wh := solvers[0].(map[string]interface{})["dns01"].(map[string]interface{})["webhook"].(map[string]interface{})

	if wh["groupName"] != "acme.example.com" || wh["solverName"] != "cpanel-solver" {
		t.Errorf("groupName=%v solverName=%v", wh["groupName"], wh["solverName"])
	}
	cfg := wh["config"].(map[string]interface{})
	// The webhook appends /execute/... itself, so a trailing slash would double it.
	if cfg["cpanelUrl"] != "https://cpanel.example.com:2083" {
		t.Errorf("cpanelUrl = %v", cfg["cpanelUrl"])
	}
	// The webhook reads the Secret by namespace/name; a bare name is rejected by it.
	if cfg["secretRef"] != "cert-manager/vesta-ssl-cp" {
		t.Errorf("secretRef = %v", cfg["secretRef"])
	}
	if strings.Contains(sprint(obj), "TOKEN") {
		t.Error("API token leaked into the ClusterIssuer")
	}
}

func TestValidateSpecCPanel(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*ProviderSpec)
		wantErr string
	}{
		{name: "valid", mutate: func(*ProviderSpec) {}},
		{name: "no token", mutate: func(s *ProviderSpec) { s.DNSCredentials = nil }, wantErr: "dnsCredentials.apiToken"},
		{name: "no url", mutate: func(s *ProviderSpec) { delete(s.DNSConfig, "cpanelUrl") }, wantErr: "cpanelUrl is required"},
		{name: "no username", mutate: func(s *ProviderSpec) { s.DNSConfig["username"] = " " }, wantErr: "username is required"},
		{name: "not a url", mutate: func(s *ProviderSpec) { s.DNSConfig["cpanelUrl"] = "cpanel.example.com" }, wantErr: "must be a URL"},
		{name: "with path", mutate: func(s *ProviderSpec) { s.DNSConfig["cpanelUrl"] = "https://h.example.com/cpsess1/" }, wantErr: "without a path"},
		{name: "plain http", mutate: func(s *ProviderSpec) { s.DNSConfig["cpanelUrl"] = "http://h.example.com:2082" }, wantErr: "must use https"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			spec := cpanelSpec()
			c.mutate(&spec)
			err := ValidateSpec(spec)
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err = %v, want it to mention %q", err, c.wantErr)
			}
		})
	}
}

func TestSaveCredentialsCPanelStoresUsernameAndToken(t *testing.T) {
	cs := fake.NewSimpleClientset()
	s := NewCertProviderService(cs, "cert-manager")
	if err := s.SaveCredentials(context.Background(), cpanelSpec()); err != nil {
		t.Fatal(err)
	}
	sec, err := cs.CoreV1().Secrets("cert-manager").Get(context.Background(), "vesta-ssl-cp", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Key names are the webhook's, not ours: it reads exactly "username" and "apiToken".
	if sec.StringData["username"] != "acct" || sec.StringData["apiToken"] != "TOKEN" {
		t.Errorf("secret data = %v", sec.StringData)
	}
	if sec.Type != corev1.SecretTypeOpaque {
		t.Errorf("type = %v", sec.Type)
	}
}

func TestProviderFromIssuerNamesCPanelWebhook(t *testing.T) {
	u := &unstructured.Unstructured{Object: newService().BuildClusterIssuer(cpanelSpec())}
	p := ProviderFromIssuer(u, "")
	if p.Solver != "DNS-01" || p.DNSProvider != DNSCPanel {
		t.Errorf("Solver=%q DNSProvider=%q", p.Solver, p.DNSProvider)
	}
}

func TestCPanelWebhookGroupFromDiscovery(t *testing.T) {
	cs := fake.NewSimpleClientset()
	s := NewCertProviderService(cs, "cert-manager")

	if g, err := s.CPanelWebhookGroup(); err != nil || g != "" {
		t.Fatalf("no webhook: group=%q err=%v", g, err)
	}

	cs.Discovery().(*fakediscovery.FakeDiscovery).Resources = []*metav1.APIResourceList{
		{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "secrets"}}},
		{GroupVersion: "jameslakin.co.uk/v1alpha1", APIResources: []metav1.APIResource{{Name: "cpanel-solver"}}},
	}
	if g, err := s.CPanelWebhookGroup(); err != nil || g != "jameslakin.co.uk" {
		t.Fatalf("group=%q err=%v, want jameslakin.co.uk", g, err)
	}
}
