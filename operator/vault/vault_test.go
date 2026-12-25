package vault

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// server answers like Vault for one path and counts what it was asked.
type server struct {
	*httptest.Server
	logins, reads int
	valid         string // the token accepted at the moment
	lease         int
	lookup        string
	renewed       bool
	lastLogin     map[string]string
}

func newServer(t *testing.T) *server {
	s := &server{valid: "good", lease: 3600}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fail := func(code int, msg string) { w.WriteHeader(code); fmt.Fprintf(w, `{"errors":[%q]}`, msg) }
		if strings.HasSuffix(r.URL.Path, "/login") {
			s.logins++
			s.lastLogin = map[string]string{}
			_ = json.NewDecoder(r.Body).Decode(&s.lastLogin)
			s.lastLogin["path"] = r.URL.Path
			fmt.Fprintf(w, `{"auth":{"client_token":%q,"lease_duration":%d}}`, s.valid, s.lease)
			return
		}
		if r.Header.Get("X-Vault-Token") != s.valid {
			fail(403, "permission denied")
			return
		}
		switch r.URL.Path {
		case "/v1/secret/data/shop/db":
			s.reads++
			fmt.Fprint(w, `{"data":{"data":{"USER":"app","PORT":5432,"BIG":12345678901234567890,"ON":true,"NONE":null,"NEST":{"a":1}},"metadata":{"version":3}}}`)
		case "/v1/kv1/shop/db":
			fmt.Fprint(w, `{"data":{"USER":"one"}}`)
		case "/v1/secret/data/empty":
			fmt.Fprint(w, `{"data":{"data":null}}`)
		case "/v1/auth/token/lookup-self":
			fmt.Fprint(w, s.lookup)
		case "/v1/auth/token/renew-self":
			s.renewed = true
			fmt.Fprint(w, `{"auth":{"client_token":"good","lease_duration":7200}}`)
		default:
			fail(404, "")
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func client(t *testing.T, cfg Config) *Client {
	t.Helper()
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestReadKeepsValuesExactly(t *testing.T) {
	s := newServer(t)
	c := client(t, Config{Address: s.URL + "/", Method: AuthToken, Credential: "good"})
	got, err := c.Read(context.Background(), "shop/db")
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"USER": "app", "PORT": "5432", "BIG": "12345678901234567890", "ON": "true", "NONE": "", "NEST": `{"a":1}`} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
	v1 := client(t, Config{Address: s.URL, Method: AuthToken, Credential: "good", Mount: "kv1", KVVersion: 1})
	if got, err := v1.Read(context.Background(), "shop/db"); err != nil || got["USER"] != "one" {
		t.Errorf("KV version 1: %v %v", got, err)
	}
}

func TestErrorsSayWhatToFix(t *testing.T) {
	s := newServer(t)
	read := func(cfg Config, path string) string {
		_, err := client(t, cfg).Read(context.Background(), path)
		if err == nil {
			t.Fatalf("%s: no error", path)
		}
		return err.Error()
	}
	ok := Config{Address: s.URL, Method: AuthToken, Credential: "good"}
	bad := Config{Address: s.URL, Method: AuthToken, Credential: "s3cr3t-token"}
	for got, want := range map[string]string{
		read(ok, "nope"):     `nothing is stored at "nope"`,
		read(ok, "empty"):    "holds no values",
		read(bad, "shop/db"): "must allow reading secret/data/shop/db",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("%q does not say %q", got, want)
		}
		if strings.Contains(got, "s3cr3t") {
			t.Errorf("the token is in the error: %q", got)
		}
	}
	if _, err := client(t, bad).Check(context.Background()); err == nil || !strings.Contains(err.Error(), "refused the token") {
		t.Errorf("check with a bad token: %v", err)
	}
	notVault := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "<html>") }))
	defer notVault.Close()
	if got := read(Config{Address: notVault.URL, Method: AuthToken, Credential: "x"}, "a"); !strings.Contains(got, "check the address") {
		t.Errorf("a web page: %q", got)
	}
}

func TestLoginIsReusedAndReplaced(t *testing.T) {
	s := newServer(t)
	c := client(t, Config{Address: s.URL, Method: AuthAppRole, Role: "rid", Credential: "sid"})
	now := time.Now()
	c.now = func() time.Time { return now }
	read := func() {
		t.Helper()
		if _, err := c.Read(context.Background(), "shop/db"); err != nil {
			t.Fatal(err)
		}
	}
	read()
	read()
	if s.logins != 1 || s.lastLogin["role_id"] != "rid" || s.lastLogin["secret_id"] != "sid" || s.lastLogin["path"] != "/v1/auth/approle/login" {
		t.Fatalf("logins=%d %v", s.logins, s.lastLogin)
	}
	now = now.Add(50 * time.Minute) // past two thirds of the hour
	read()
	if s.logins != 2 {
		t.Errorf("an ageing login was not replaced: %d", s.logins)
	}
	s.valid = "other" // revoked at the server
	read()
	if s.logins != 3 {
		t.Errorf("a revoked login was not replaced: %d", s.logins)
	}
}

func TestKubernetesSignInSendsTheMountedToken(t *testing.T) {
	s := newServer(t)
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("jwt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := client(t, Config{Address: s.URL, Method: AuthKubernetes, AuthMount: "k8s/prod", Role: "vesta", TokenFile: file})
	if _, err := c.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.lastLogin["jwt"] != "jwt" || s.lastLogin["role"] != "vesta" || s.lastLogin["path"] != "/v1/auth/k8s/prod/login" {
		t.Errorf("login = %v", s.lastLogin)
	}
}

func TestTokenIsRenewedWellBeforeItExpires(t *testing.T) {
	for lookup, want := range map[string]struct {
		renewed bool
		left    time.Duration
	}{
		`{"data":{"ttl":3000,"creation_ttl":3600,"renewable":true}}`:                {false, 3000 * time.Second},
		`{"data":{"ttl":10,"creation_ttl":20,"renewable":true}}`:                    {true, 7200 * time.Second},
		`{"data":{"ttl":1000,"creation_ttl":3600,"renewable":true}}`:                {true, 7200 * time.Second},
		`{"data":{"ttl":1000,"creation_ttl":3600,"renewable":false}}`:               {false, 1000 * time.Second},
		`{"data":{"ttl":1000,"creation_ttl":0,"period":3600,"renewable":true}}`:     {true, 7200 * time.Second},
		`{"data":{"ttl":0,"creation_ttl":0,"renewable":false,"policies":["root"]}}`: {false, 0},
	} {
		s := newServer(t)
		s.lookup = lookup
		c := client(t, Config{Address: s.URL, Method: AuthToken, Credential: "good"})
		now := time.Now()
		c.now = func() time.Time { return now }
		expires, err := c.Check(context.Background())
		if err != nil || s.renewed != want.renewed {
			t.Errorf("%s: renewed=%v err=%v", lookup, s.renewed, err)
		}
		if want.left == 0 != expires.IsZero() || (want.left > 0 && !expires.Equal(now.Add(want.left))) {
			t.Errorf("%s: expires %v", lookup, expires)
		}
	}
}

// Fifty secrets on an unreachable store must not each wait for a timeout.
func TestAnUnreachableStoreIsNotAskedAgainAtOnce(t *testing.T) {
	s := newServer(t)
	address := s.URL
	s.Close()
	c := client(t, Config{Address: address, Method: AuthToken, Credential: "good"})
	now := time.Now()
	c.now = func() time.Time { return now }
	_, first := c.Read(context.Background(), "shop/db")
	if first == nil || !strings.Contains(first.Error(), "could not reach "+address) {
		t.Fatalf("%v", first)
	}
	if !c.downTill.Equal(now.Add(downFor)) {
		t.Error("the failure was not remembered")
	}
	if _, again := c.Read(context.Background(), "shop/db"); again != first {
		t.Errorf("asked again: %v", again)
	}
}

func TestRedirectsNeverLoseEncryption(t *testing.T) {
	plain := newServer(t)
	secure := httptest.NewTLSServer(http.RedirectHandler(plain.URL+"/v1/secret/data/shop/db", http.StatusTemporaryRedirect))
	defer secure.Close()
	c := client(t, Config{Address: secure.URL, Method: AuthToken, Credential: "good"})
	c.http.Transport = secure.Client().Transport
	if _, err := c.Read(context.Background(), "shop/db"); err == nil || !strings.Contains(err.Error(), "https to http") {
		t.Errorf("followed: %v", err)
	}
	standby := httptest.NewServer(http.RedirectHandler(plain.URL+"/v1/secret/data/shop/db", http.StatusTemporaryRedirect))
	defer standby.Close()
	if got, err := client(t, Config{Address: standby.URL, Method: AuthToken, Credential: "good"}).Read(context.Background(), "shop/db"); err != nil || got["USER"] != "app" {
		t.Errorf("a standby's redirect: %v %v", got, err)
	}
}
