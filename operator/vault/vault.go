// Package vault reads key/value secrets from HashiCorp Vault or OpenBao, which share an API.
//
// It is written against the HTTP API rather than either project's client library: three
// calls are needed, and the libraries bring a large dependency tree for the rest.
package vault

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Ways to sign in.
const (
	AuthToken      = "token"
	AuthAppRole    = "approle"
	AuthKubernetes = "kubernetes"
)

const (
	requestTimeout = 10 * time.Second
	// maxResponse is well above what fits in a Kubernetes Secret.
	maxResponse = 4 << 20
	// downFor is how long a store that could not be reached is taken to be down. Many
	// secrets may use one store, and each waiting for its own timeout would hold up every
	// other secret Vesta manages.
	downFor = 20 * time.Second
	// neverExpiresCache is how long a login without an expiry is reused.
	neverExpiresCache = time.Hour
)

// Config says where a store is and how to sign in to it.
type Config struct {
	Address   string
	Namespace string // Vault Enterprise and HCP namespaces, not a Kubernetes one
	Mount     string
	KVVersion int
	CABundle  string

	Method    string
	AuthMount string // where the auth method is mounted; empty means its default
	Role      string // kubernetes: role name. approle: role ID
	// Credential is the token, or the AppRole secret ID.
	Credential string
	// TokenFile holds the service account token sent for kubernetes auth.
	TokenFile string
}

// Client talks to one store. Safe for concurrent use.
type Client struct {
	cfg  Config
	http *http.Client
	now  func() time.Time

	mu        sync.Mutex
	token     string
	reuseTill time.Time
	downTill  time.Time
	downErr   error
}

// New prepares a client. It makes no requests.
func New(cfg Config) (*Client, error) {
	u, err := url.Parse(cfg.Address)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("the address must be an http or https URL")
	}
	cfg.Address = strings.TrimRight(cfg.Address, "/")
	if cfg.KVVersion == 0 {
		cfg.KVVersion = 2
	}
	if cfg.Mount == "" {
		cfg.Mount = "secret"
	}
	if cfg.AuthMount == "" {
		cfg.AuthMount = cfg.Method
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CABundle != "" {
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM([]byte(cfg.CABundle)) {
			return nil, fmt.Errorf("the CA certificate is not valid PEM")
		}
		transport.TLSClientConfig.RootCAs = pool
	}
	return &Client{
		cfg: cfg,
		now: time.Now,
		http: &http.Client{
			Transport: transport,
			Timeout:   requestTimeout,
			// A standby node answers by redirecting to the active one, so redirects are
			// followed, but never from an encrypted connection to a plain one.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) > 3 {
					return errors.New("too many redirects")
				}
				if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
					return errors.New("refusing to follow a redirect from https to http")
				}
				return nil
			},
		},
	}, nil
}

// statusError is an answer other than success.
type statusError struct {
	code   int
	detail string
}

func (e *statusError) Error() string {
	if e.detail == "" {
		return fmt.Sprintf("the store answered %d %s", e.code, http.StatusText(e.code))
	}
	return fmt.Sprintf("the store answered %d: %s", e.code, e.detail)
}

func statusOf(err error) int {
	var se *statusError
	if errors.As(err, &se) {
		return se.code
	}
	return 0
}

type authInfo struct {
	ClientToken   string `json:"client_token"`
	LeaseDuration int64  `json:"lease_duration"`
}

type response struct {
	Data     json.RawMessage `json:"data"`
	Auth     *authInfo       `json:"auth"`
	Errors   []string        `json:"errors"`
	Warnings []string        `json:"warnings"`
}

func escapePath(p string) string {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

func (c *Client) do(ctx context.Context, method, path, token string, body any) (*response, error) {
	c.mu.Lock()
	down, downErr := c.now().Before(c.downTill), c.downErr
	c.mu.Unlock()
	if down {
		return nil, downErr
	}

	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.cfg.Address+"/v1/"+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Vault-Request", "true")
	if token != "" {
		req.Header.Set("X-Vault-Token", token)
	}
	if c.cfg.Namespace != "" {
		req.Header.Set("X-Vault-Namespace", c.cfg.Namespace)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the method and URL, which say nothing the store's address does not
		}
		err = fmt.Errorf("could not reach %s: %w", c.cfg.Address, err)
		if ctx.Err() == nil {
			c.mu.Lock()
			c.downTill, c.downErr = c.now().Add(downFor), err
			c.mu.Unlock()
		}
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, fmt.Errorf("reading the answer from %s: %w", c.cfg.Address, err)
	}
	if len(raw) > maxResponse {
		return nil, fmt.Errorf("the answer from %s is too large", c.cfg.Address)
	}

	var out response
	decodeErr := json.Unmarshal(raw, &out)
	if resp.StatusCode >= 300 {
		detail := strings.Join(append(out.Errors, out.Warnings...), "; ")
		if resp.StatusCode == http.StatusServiceUnavailable && detail == "" {
			detail = "it is sealed or not ready"
		}
		if len(detail) > 500 {
			detail = detail[:500]
		}
		return nil, &statusError{resp.StatusCode, strings.TrimSpace(strings.ReplaceAll(detail, "\n", " "))}
	}
	if decodeErr != nil && len(raw) > 0 {
		return nil, fmt.Errorf("%s did not answer like Vault or OpenBao; check the address", c.cfg.Address)
	}
	return &out, nil
}

// signIn returns a token to use, signing in when there is none to reuse.
func (c *Client) signIn(ctx context.Context) (string, error) {
	if c.cfg.Method == AuthToken {
		if c.cfg.Credential == "" {
			return "", errors.New("no token is stored for this store")
		}
		return c.cfg.Credential, nil
	}

	c.mu.Lock()
	token, valid := c.token, c.now().Before(c.reuseTill)
	c.mu.Unlock()
	if token != "" && valid {
		return token, nil
	}

	body := map[string]string{}
	switch c.cfg.Method {
	case AuthAppRole:
		body["role_id"], body["secret_id"] = c.cfg.Role, c.cfg.Credential
	case AuthKubernetes:
		jwt, err := os.ReadFile(c.cfg.TokenFile)
		if err != nil {
			return "", fmt.Errorf("kubernetes sign-in needs the operator's service account token, which could not be read: %w", err)
		}
		body["role"], body["jwt"] = c.cfg.Role, strings.TrimSpace(string(jwt))
	default:
		return "", fmt.Errorf("unknown sign-in method %q", c.cfg.Method)
	}

	resp, err := c.do(ctx, http.MethodPost, "auth/"+escapePath(c.cfg.AuthMount)+"/login", "", body)
	if err != nil {
		if statusOf(err) != 0 {
			return "", fmt.Errorf("signing in with %s failed: %w", c.cfg.Method, err)
		}
		return "", err
	}
	if resp.Auth == nil || resp.Auth.ClientToken == "" {
		return "", fmt.Errorf("signing in with %s returned no token", c.cfg.Method)
	}
	reuse := neverExpiresCache
	if resp.Auth.LeaseDuration > 0 {
		reuse = time.Duration(resp.Auth.LeaseDuration) * time.Second * 2 / 3
	}
	c.mu.Lock()
	c.token, c.reuseTill = resp.Auth.ClientToken, c.now().Add(reuse)
	c.mu.Unlock()
	return resp.Auth.ClientToken, nil
}

func (c *Client) forgetToken() {
	c.mu.Lock()
	c.token = ""
	c.mu.Unlock()
}

// Read returns the values stored at path. Values that are not text are returned as JSON.
func (c *Client) Read(ctx context.Context, path string) (map[string]string, error) {
	api := escapePath(c.cfg.Mount) + "/"
	if c.cfg.KVVersion != 1 {
		api += "data/"
	}
	api += escapePath(path)

	var resp *response
	for attempt := 0; ; attempt++ {
		token, err := c.signIn(ctx)
		if err != nil {
			return nil, err
		}
		resp, err = c.do(ctx, http.MethodGet, api, token, nil)
		if err == nil {
			break
		}
		switch statusOf(err) {
		case http.StatusForbidden:
			// A reused login may have been revoked. A token entered by hand has no
			// replacement, so there is nothing to retry with.
			if attempt == 0 && c.cfg.Method != AuthToken {
				c.forgetToken()
				continue
			}
			return nil, fmt.Errorf("the store refused to read %q; its policy must allow reading %s", path, api)
		case http.StatusNotFound:
			return nil, fmt.Errorf("nothing is stored at %q in %q (looked for KV version %d)", path, c.cfg.Mount, c.cfg.KVVersion)
		}
		return nil, err
	}

	raw := resp.Data
	if c.cfg.KVVersion != 1 {
		var v2 struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &v2); err != nil {
			return nil, fmt.Errorf("could not read the answer for %q", path)
		}
		raw = v2.Data
	}
	// Decoded one level at a time so numbers keep every digit.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || len(fields) == 0 {
		return nil, fmt.Errorf("%q in %q holds no values", path, c.cfg.Mount)
	}
	values := make(map[string]string, len(fields))
	for k, v := range fields {
		var s string
		if string(v) != "null" && json.Unmarshal(v, &s) != nil {
			s = string(v)
		}
		values[k] = s
	}
	return values, nil
}

// Check signs in and reports when the login Vesta holds runs out, or zero when it does not.
// A token that was entered by hand is renewed once a third of its life is gone; the other methods
// sign in again by themselves.
func (c *Client) Check(ctx context.Context) (time.Time, error) {
	c.mu.Lock()
	c.downTill = time.Time{} // a check is a question about now
	c.mu.Unlock()
	if c.cfg.Method != AuthToken {
		c.forgetToken()
		_, err := c.signIn(ctx)
		return time.Time{}, err
	}

	token, err := c.signIn(ctx)
	if err != nil {
		return time.Time{}, err
	}
	resp, err := c.do(ctx, http.MethodGet, "auth/token/lookup-self", token, nil)
	if err != nil {
		if statusOf(err) == http.StatusForbidden {
			return time.Time{}, errors.New("the store refused the token: it has expired, was revoked, or was mistyped")
		}
		return time.Time{}, err
	}
	var self struct {
		TTL         int64 `json:"ttl"`
		CreationTTL int64 `json:"creation_ttl"`
		Period      int64 `json:"period"`
		Renewable   bool  `json:"renewable"`
	}
	if err := json.Unmarshal(resp.Data, &self); err != nil {
		return time.Time{}, errors.New("could not read what the store says about the token")
	}
	if self.TTL <= 0 {
		return time.Time{}, nil
	}
	full := self.CreationTTL
	if self.Period > 0 {
		full = self.Period
	}
	if self.Renewable && self.TTL*3 <= full*2 {
		renewed, err := c.do(ctx, http.MethodPost, "auth/token/renew-self", token, map[string]string{})
		if err == nil && renewed.Auth != nil {
			self.TTL = renewed.Auth.LeaseDuration
		}
		// A failed renewal is not a failed check: the token still works, and its expiry
		// date, which no longer moves, is shown.
	}
	return c.now().Add(time.Duration(self.TTL) * time.Second), nil
}
