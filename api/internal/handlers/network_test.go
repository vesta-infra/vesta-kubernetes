package handlers

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"kubernetes.getvesta.sh/api/internal/db"
)

func clientIP(remote, forwarded string) string {
	r := gin.New()
	_ = r.SetTrustedProxies(nil)
	r.Use(ClientAddress())
	r.GET("/", func(c *gin.Context) { c.String(200, c.ClientIP()) })
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = remote
	if forwarded != "" {
		req.Header.Set("X-Forwarded-For", forwarded)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Body.String()
}

func TestClientAddressBelievesOnlyTrustedProxies(t *testing.T) {
	for _, tc := range []struct{ trusted, remote, forwarded, want string }{
		{"", "10.42.0.9:1234", "198.51.100.1", "10.42.0.9"},
		{"10.42.0.0/16", "10.42.0.9:1234", "198.51.100.1, 10.42.0.7", "198.51.100.1"},
		// What the visitor wrote in the header themselves stays to the left, unread.
		{"10.42.0.0/16", "10.42.0.9:1234", "1.1.1.1, 198.51.100.1, 10.42.0.7", "198.51.100.1"},
		{"10.42.0.0/16", "203.0.113.5:1234", "198.51.100.1", "203.0.113.5"},
		{"10.42.0.0/16", "10.42.0.9:1234", "", "10.42.0.9"},
		{"fd00::/8", "[fd00::1]:1234", "2001:db8::5", "2001:db8::5"},
	} {
		t.Setenv("VESTA_TRUSTED_PROXIES", tc.trusted)
		if got := clientIP(tc.remote, tc.forwarded); got != tc.want {
			t.Errorf("%+v: got %s", tc, got)
		}
	}
}

func TestNetworkInputIsChecked(t *testing.T) {
	for _, bad := range []string{"vesta.example.com", "https://", "https://a.com/path", "ftp://a.com", "https://u:p@a.com", "https://a.com,https://b.com"} {
		if v, err := cleanOrigin(bad); err == nil {
			t.Errorf("%q became %q", bad, v)
		}
	}
	if v, err := cleanOrigin(" https://Vesta.Example.com:8443/ "); err != nil || v != "https://vesta.example.com:8443" {
		t.Errorf("got %q, %v", v, err)
	}
	for _, bad := range []string{"0.0.0.0/0", "::/0", "ingress", "10.0.0.0/40"} {
		if _, err := cleanProxies([]string{bad}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if list, err := cleanProxies([]string{" 10.42.0.0/16 ", "", "192.0.2.1"}); err != nil || strings.Join(list, ",") != "10.42.0.0/16,192.0.2.1" {
		t.Errorf("got %v, %v", list, err)
	}
}

func TestSavedNetworkSettingsReplaceTheEnvironment(t *testing.T) {
	dsn := os.Getenv("VESTA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("VESTA_TEST_DATABASE_URL is not set")
	}
	database, err := db.New(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ctx := context.Background()
	network.db = database
	network.refresh()
	defer func() {
		for _, key := range []string{db.SettingPublicURL, db.SettingTrustedProxies, db.SettingAllowedOrigins} {
			_ = database.DeleteSetting(ctx, key)
		}
		network.db = nil
	}()
	t.Setenv("VESTA_PUBLIC_URL", "https://env.example.com/")
	t.Setenv("VESTA_TRUSTED_PROXIES", "192.0.2.0/24")
	h := &Handler{DB: database}
	r := gin.New()
	r.PUT("/network", h.SetNetworkSettings)
	put := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("PUT", "/network", strings.NewReader(body)))
		return w
	}

	if publicBaseURL() != "https://env.example.com" || clientIP("192.0.2.1:1", "198.51.100.1") != "198.51.100.1" {
		t.Error("the environment is not the default")
	}
	expect(t, put(`{"trustedProxies":["10.42.0.0/16"],"allowedOrigins":["https://b.example.com"]}`), 200, "saved")
	// In effect at once, and the field that was not sent still comes from the environment.
	if publicBaseURL() != "https://env.example.com" || clientIP("192.0.2.1:1", "198.51.100.1") != "192.0.2.1" ||
		clientIP("10.42.0.9:1", "198.51.100.1") != "198.51.100.1" {
		t.Error("the saved proxies are not in effect")
	}
	if got := strings.Join(allowedWebAuthnOrigins(), " "); got != "https://env.example.com https://b.example.com" {
		t.Errorf("passkey origins = %s", got)
	}
	// Emptying is a choice too, and must not fall back.
	expect(t, put(`{"trustedProxies":[]}`), 200, "saved")
	if clientIP("192.0.2.1:1", "198.51.100.1") != "192.0.2.1" {
		t.Error("an emptied list fell back to the environment")
	}

	// The public address follows the dashboard's hostname, but not when it is another one.
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("PUT", "/", nil)
	h.followPublicURL(c, UIDomainSettings{Host: "other.example.com"}, UIDomainSettings{Host: "new.example.com", TLS: true})
	if publicBaseURL() != "https://env.example.com" {
		t.Error("a public address set on purpose was replaced")
	}
	h.followPublicURL(c, UIDomainSettings{Host: "env.example.com"}, UIDomainSettings{Host: "new.example.com", TLS: true})
	if publicBaseURL() != "https://new.example.com" {
		t.Errorf("public address = %s", publicBaseURL())
	}
}
