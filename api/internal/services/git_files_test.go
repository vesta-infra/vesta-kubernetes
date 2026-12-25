package services

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/git"
)

func archive(t *testing.T, files ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": "sha"}})
	for _, f := range files {
		body := "body of " + f
		if err := tw.WriteHeader(&tar.Header{Name: f, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.WriteHeader(&tar.Header{Name: "top/deploy/link.yaml", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink})
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func names(files map[string][]byte) []string {
	out := []string{}
	for n := range files {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func TestReadingFilesFromEachHost(t *testing.T) {
	cs := fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "tok", Namespace: vestaNamespace}, Data: map[string][]byte{"token": []byte("s3cret")}})
	nested := archive(t, "top/deploy/web.yaml", "top/deploy/sub/api.yml", "top/deploy/readme.md", "top/deployment/x.yaml", "top/root.yaml")
	flat := archive(t, "deploy/web.yaml", "deploy/sub/api.yml", "deploy/readme.md")

	// Where GitHub sends an archive request. It must not be handed the token.
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization")+r.Header.Get("PRIVATE-TOKEN") != "" {
			t.Error("the token followed a redirect to another host")
		}
		_, _ = w.Write(nested)
	}))
	defer elsewhere.Close()

	for _, tc := range []struct {
		name, auth string
		routes     map[string]string // path?query to body; "@x" is special
		provider   func(url string) (git.FileReader, git.Connection)
	}{
		{"github", "Bearer s3cret", map[string]string{
			"/repos/acme/web/git/ref/heads/feature/a": `{"object":{"sha":"abc"}}`,
			"/repos/acme/web/tarball/abc":             "@redirect",
		}, func(u string) (git.FileReader, git.Connection) {
			p := NewGitHubProvider(NewGitHubAppService(cs), nil)
			p.api = u
			return p, git.Connection{SecretName: "tok", Metadata: map[string]string{git.AuthKey: git.AuthToken}}
		}},
		{"gitlab", "s3cret", map[string]string{
			"/api/v4/projects/acme%2Fweb/repository/branches/feature%2Fa":                  `{"commit":{"id":"abc"}}`,
			"/api/v4/projects/acme%2Fweb/repository/archive.tar.gz?path=deploy&sha=abc":    "@redirect",
			"/api/v4/projects/acme%2Fweb/repository/archive.tar.gz?path=deploy%2Fx&sha=ab": "@redirect",
		}, func(u string) (git.FileReader, git.Connection) {
			return NewGitLabProvider(cs), git.Connection{SecretName: "tok", BaseURL: u}
		}},
		{"bitbucket data center", "Bearer s3cret", map[string]string{
			"/rest/api/1.0/projects/acme/repos/web/branches?limit=1000&filterText=feature%2Fa": `{"values":[{"displayId":"feature/ab","latestCommit":"no"},{"displayId":"feature/a","latestCommit":"abc"}]}`,
			"/rest/api/1.0/projects/acme/repos/web/archive?at=abc&format=tar.gz&path=deploy":   "@flat",
		}, func(u string) (git.FileReader, git.Connection) {
			return NewBitbucketProvider(cs), git.Connection{SecretName: "tok", BaseURL: u}
		}},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("Authorization") + r.Header.Get("PRIVATE-TOKEN"); got != tc.auth {
				t.Errorf("%s: authenticated with %q", tc.name, got)
			}
			body, ok := tc.routes[r.URL.RequestURI()]
			switch {
			case !ok:
				w.WriteHeader(http.StatusNotFound)
			case body == "@redirect":
				http.Redirect(w, r, elsewhere.URL+"/x", http.StatusFound)
			case body == "@flat":
				_, _ = w.Write(flat)
			default:
				fmt.Fprint(w, body)
			}
		}))
		p, conn := tc.provider(srv.URL)
		repo, ctx := git.RepoRef{Provider: "x", Host: "git.test", Path: "acme/web"}, context.Background()

		if sha, err := p.Head(ctx, conn, repo, "feature/a"); err != nil || sha != "abc" {
			t.Errorf("%s: head %q %v", tc.name, sha, err)
		}
		if _, err := p.Head(ctx, conn, repo, "nope"); err == nil || !strings.Contains(err.Error(), `branch "nope"`) {
			t.Errorf("%s: missing branch: %v", tc.name, err)
		}
		files, err := p.YAMLFiles(ctx, conn, repo, "abc", "/deploy/")
		if err != nil || !reflect.DeepEqual(names(files), []string{"deploy/sub/api.yml", "deploy/web.yaml"}) {
			t.Errorf("%s: %v %v", tc.name, names(files), err)
		}
		if !strings.HasSuffix(string(files["deploy/web.yaml"]), "deploy/web.yaml") {
			t.Errorf("%s: wrong content %q", tc.name, files["deploy/web.yaml"])
		}
		if files, err := p.YAMLFiles(ctx, conn, repo, "gone", "deploy"); err != nil || len(files) != 0 {
			t.Errorf("%s: a missing folder: %v %v", tc.name, files, err)
		}
		srv.Close()
	}
}

func TestFileSetLimits(t *testing.T) {
	s := git.NewFileSet("")
	if err := s.Add("big.yaml", strings.NewReader(strings.Repeat("x", 1<<20+1))); err == nil {
		t.Error("a file over 1 MB was accepted")
	}
	var err error
	for i := 0; i < 1001 && err == nil; i++ {
		err = s.Add(fmt.Sprint(i, ".yaml"), strings.NewReader("x"))
	}
	if err == nil {
		t.Error("no limit on the number of files")
	}
	if git.CleanDir("../../etc") != "etc" || git.CleanDir(" / ") != "" || git.CleanDir("./a//b/") != "a/b" {
		t.Error("CleanDir")
	}
	if one := git.NewFileSet("deploy/vesta.yaml"); !one.Wants("deploy/vesta.yaml") || one.Wants("deploy/other.yaml") {
		t.Error("a single file as the path")
	}
}
