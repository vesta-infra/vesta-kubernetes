package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/git"
	"kubernetes.getvesta.sh/api/internal/services"
)

// The host and the API base must agree, which is why only one is asked for. Two fields that
// have to match are two fields that can disagree -- and a connection whose host does not
// match its base URL never matches any push, silently.
func TestConnectionEndpoint(t *testing.T) {
	cases := []struct {
		name     string
		provider string
		baseURL  string
		wantHost string
		wantBase string
	}{
		{"gitlab saas", "gitlab", "", "gitlab.com", ""},
		{"bitbucket saas", "bitbucket", "", "bitbucket.org", ""},

		{"self-managed with scheme", "gitlab", "https://gitlab.internal", "gitlab.internal", "https://gitlab.internal"},
		{"self-managed without scheme", "gitlab", "gitlab.internal", "gitlab.internal", "https://gitlab.internal"},
		{"trailing slash", "gitlab", "https://gitlab.internal/", "gitlab.internal", "https://gitlab.internal"},
		{"port survives", "gitlab", "https://gitlab.internal:8443", "gitlab.internal:8443", "https://gitlab.internal:8443"},
		{"case folded host", "gitlab", "https://GitLab.Internal", "gitlab.internal", "https://GitLab.Internal"},
		{"http is preserved", "bitbucket", "http://bitbucket.internal", "bitbucket.internal", "http://bitbucket.internal"},
		{"whitespace", "gitlab", "  https://gitlab.internal  ", "gitlab.internal", "https://gitlab.internal"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host, base, err := connectionEndpoint(tc.provider, tc.baseURL)
			if err != nil {
				t.Fatalf("connectionEndpoint(%q, %q): %v", tc.provider, tc.baseURL, err)
			}
			if host != tc.wantHost {
				t.Errorf("host = %q, want %q", host, tc.wantHost)
			}
			if base != tc.wantBase {
				t.Errorf("base = %q, want %q", base, tc.wantBase)
			}
		})
	}
}

// An empty base URL must stay empty rather than becoming a literal. The providers read an
// absent base as "use the SaaS API", and Bitbucket additionally reads a present one as
// "this is Data Center" -- a different REST API, different payloads, different everything.
func TestSaaSConnectionHasNoBaseURL(t *testing.T) {
	for _, provider := range []string{"gitlab", "bitbucket"} {
		_, base, err := connectionEndpoint(provider, "")
		if err != nil {
			t.Fatalf("connectionEndpoint(%q, \"\"): %v", provider, err)
		}
		if base != "" {
			t.Errorf("%s SaaS connection got base URL %q, want empty", provider, base)
		}
	}
}

func TestConnectionEndpointRejectsGarbage(t *testing.T) {
	for _, bad := range []string{"https://", "://nope", "http://"} {
		if host, base, err := connectionEndpoint("gitlab", bad); err == nil {
			t.Errorf("connectionEndpoint(gitlab, %q) = (%q, %q), want an error", bad, host, base)
		}
	}
}

// fakeGitHub answers a token check with a fixed error.
type fakeGitHub struct {
	git.Provider
	check error
}

func (fakeGitHub) Kind() string                               { return git.ProviderGitHub }
func (f fakeGitHub) CheckToken(context.Context, string) error { return f.check }

func TestRefusedGitHubTokenIsNotStored(t *testing.T) {
	for name, tc := range map[string]struct {
		body  string
		check error
	}{
		"rejected by GitHub": {`{"provider":"github","token":"bad"}`, services.ErrTokenRejected},
		"enterprise server":  {`{"provider":"github","token":"t","baseUrl":"https://github.acme.example"}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			h := newEnvHandler(t)
			clientset := fake.NewSimpleClientset()
			h.K8s.Clientset = clientset
			h.GitProviders = git.NewRegistry(fakeGitHub{check: tc.check})
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("POST", "/", strings.NewReader(tc.body))
			h.CreateGitConnection(c)
			if w.Code != http.StatusBadRequest || len(clientset.Actions()) != 0 {
				t.Errorf("%d %s, cluster calls %v", w.Code, w.Body, clientset.Actions())
			}
		})
	}
}

func TestWebhookSecretOfAGitHubTokenConnection(t *testing.T) {
	h := newEnvHandler(t)
	clientset := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "vesta-git-1", Namespace: vestaSystemNS},
		Data:       map[string][]byte{"token": []byte("t"), "webhook-secret": []byte("hush")}})
	h.K8s.Clientset = clientset
	h.GitHubApp = services.NewGitHubAppService(clientset)
	conn := git.Connection{Provider: "github", SecretName: "vesta-git-1", Metadata: map[string]string{git.AuthKey: git.AuthToken}}
	if got := h.webhookSecretFor(context.Background(), conn); got != "hush" {
		t.Errorf("secret %q; every push would be refused", got)
	}
}
