package services

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/git"
)

func tokenProvider(t *testing.T, token string, answer func(w http.ResponseWriter, r *http.Request)) (*GitHubProvider, git.Connection) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		answer(w, r)
	}))
	t.Cleanup(srv.Close)
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "vesta-git-1", Namespace: vestaNamespace}, Data: map[string][]byte{"token": []byte(token + "\n")}}
	// No GitHub App is configured, which is the point of using a token.
	p := NewGitHubProvider(NewGitHubAppService(fake.NewSimpleClientset(secret)), nil)
	p.api = srv.URL
	return p, git.Connection{ID: "1", Provider: "github", Host: "github.com", SecretName: "vesta-git-1", Metadata: map[string]string{git.AuthKey: git.AuthToken}}
}

func TestGitHubTokenListsEveryPageOfRepos(t *testing.T) {
	p, conn := tokenProvider(t, "good", func(w http.ResponseWriter, r *http.Request) {
		n := map[string]int{"1": 100, "2": 1}[r.URL.Query().Get("page")]
		var items []string
		for i := 0; i < n; i++ {
			items = append(items, fmt.Sprintf(`{"full_name":"acme/r%s-%d","private":true,"default_branch":"trunk"}`, r.URL.Query().Get("page"), i))
		}
		io.WriteString(w, "["+strings.Join(items, ",")+"]")
	})
	repos, err := p.ListRepos(context.Background(), conn)
	if err != nil || len(repos) != 101 {
		t.Fatalf("%d repos, err %v", len(repos), err)
	}
	if r := repos[100]; r.Ref.Path != "acme/r2-0" || !r.Private || r.DefaultRef != "trunk" || r.ConnectionID != "1" {
		t.Errorf("last repo %+v", r)
	}
}

func TestGitHubTokenBranchesAndCloneCredential(t *testing.T) {
	p, conn := tokenProvider(t, "good", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/web/branches" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		io.WriteString(w, `[{"name":"main"},{"name":"dev"}]`)
	})
	ref, _ := git.ParseRepoRef("github", "", "acme/web")
	if got, err := p.ListBranches(context.Background(), conn, ref); err != nil || strings.Join(got, ",") != "main,dev" {
		t.Errorf("branches %v, err %v", got, err)
	}
	if cred, err := p.CredentialFor(context.Background(), conn, ref); err != nil || cred.Token != "good" || cred.Username != "x-access-token" {
		t.Errorf("credential %+v, err %v", cred, err)
	}

	// A GitHub App connection must not start using whatever token its secret might hold.
	conn.Metadata = nil
	if cred, err := p.CredentialFor(context.Background(), conn, ref); err == nil {
		t.Errorf("App connection answered with %+v", cred)
	}
}

func TestGitHubTokenCheckTellsRefusalFromTrouble(t *testing.T) {
	p, _ := tokenProvider(t, "good", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"login":"me"}`) })
	if err := p.CheckToken(context.Background(), "good"); err != nil {
		t.Errorf("good token: %v", err)
	}
	if err := p.CheckToken(context.Background(), "bad"); !errors.Is(err, ErrTokenRejected) {
		t.Errorf("bad token: %v", err)
	}
	p.api = "http://127.0.0.1:1"
	if err := p.CheckToken(context.Background(), "good"); err == nil || errors.Is(err, ErrTokenRejected) {
		t.Errorf("GitHub unreachable: %v", err)
	}
}
