package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/models"
)

// How this Vesta is reached: the address links in email use, the proxies whose word is taken
// for a client's address, and the browser origins accepted besides Vesta's own.
//
// All three were environment variables only. They still are the default, and a value saved in
// Settings replaces it.

type networkSettings struct {
	PublicURL      string
	TrustedProxies []string
	AllowedOrigins []string
}

// networkCacheFor bounds how long another API replica can go on using an old value. The one
// that saved it uses the new one at once.
const networkCacheFor = 30 * time.Second

// network is package-level because the WebSocket upgrader that needs it is.
var network = &networkState{}

type networkState struct {
	mu      sync.Mutex
	db      *db.DB
	read    time.Time
	value   networkSettings
	proxies *gin.Engine // nil trusts none
	trusted []string    // what proxies was built from
}

func networkFromEnv() networkSettings {
	return networkSettings{
		PublicURL:      strings.TrimRight(strings.TrimSpace(os.Getenv("VESTA_PUBLIC_URL")), "/"),
		TrustedProxies: splitList(os.Getenv("VESTA_TRUSTED_PROXIES")),
		AllowedOrigins: splitAllowedOrigins(os.Getenv("VESTA_ALLOWED_ORIGINS")),
	}
}

func splitList(raw string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\r' || r == '\t' })
}

func (n *networkState) get() (networkSettings, *gin.Engine) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.db == nil {
		n.value = networkFromEnv()
	} else if n.read.IsZero() || time.Since(n.read) > networkCacheFor {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		value, err := n.load(ctx)
		cancel()
		if err == nil || n.read.IsZero() {
			n.value = value
		}
		// Set on failure too, or every request would wait for a database that is down.
		n.read = time.Now()
	}
	if !slices.Equal(n.trusted, n.value.TrustedProxies) {
		n.trusted, n.proxies = n.value.TrustedProxies, nil
		if len(n.trusted) > 0 {
			engine := gin.New()
			if err := engine.SetTrustedProxies(n.trusted); err != nil {
				log.Printf("[network] trusting no proxies: %v", err)
			} else {
				n.proxies = engine
			}
		}
	}
	return n.value, n.proxies
}

// load reads the saved settings over the environment's. On error it returns the latter.
func (n *networkState) load(ctx context.Context) (networkSettings, error) {
	env := networkFromEnv()
	out := env
	for key, apply := range map[string]func(string){
		db.SettingPublicURL:      func(v string) { out.PublicURL = v },
		db.SettingTrustedProxies: func(v string) { out.TrustedProxies = splitList(v) },
		db.SettingAllowedOrigins: func(v string) { out.AllowedOrigins = splitAllowedOrigins(v) },
	} {
		v, err := n.db.GetSetting(ctx, key)
		if errors.Is(err, db.ErrNotFound) {
			continue
		}
		if err != nil {
			return env, err
		}
		apply(v)
	}
	return out, nil
}

func (n *networkState) refresh() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.read = time.Time{}
}

// publicBaseURL returns the externally reachable base URL of this Vesta instance, with
// any trailing slash removed. Links in outbound email must be built from this rather
// than from request headers, which the caller controls.
func publicBaseURL() string {
	settings, _ := network.get()
	return settings.PublicURL
}

// CheckNetworkEnv reports a VESTA_TRUSTED_PROXIES that cannot be used, so that the process
// can refuse to start instead of quietly recording the wrong addresses.
func CheckNetworkEnv() error {
	return gin.New().SetTrustedProxies(networkFromEnv().TrustedProxies)
}

const peerAddressKey = "peerAddress"

// ClientAddress replaces the request's remote address with the client's own when it came
// through a trusted proxy, so everything after it can call c.ClientIP().
//
// The router itself trusts no proxy. Its list cannot be changed while it serves, and this
// one can: gin still does the working out, in an engine rebuilt when the list changes.
func ClientAddress() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(peerAddressKey, c.Request.RemoteAddr)
		if _, proxies := network.get(); proxies != nil {
			reader := gin.CreateTestContextOnly(nil, proxies)
			reader.Request = c.Request
			if ip := reader.ClientIP(); ip != "" {
				c.Request.RemoteAddr = net.JoinHostPort(ip, "0")
			}
		}
		c.Next()
	}
}

// GetNetworkSettings returns the settings in effect, and how this very request looked: which
// address to trust is hard to guess and easy to read off.
func (h *Handler) GetNetworkSettings(c *gin.Context) {
	settings, _ := network.get()
	peer, _, _ := net.SplitHostPort(c.GetString(peerAddressKey))
	c.JSON(http.StatusOK, gin.H{
		"publicUrl":      settings.PublicURL,
		"trustedProxies": emptyNotNull(settings.TrustedProxies),
		"allowedOrigins": emptyNotNull(settings.AllowedOrigins),
		"request": gin.H{
			"address":      c.ClientIP(),
			"connection":   peer,
			"forwardedFor": c.GetHeader("X-Forwarded-For"),
		},
	})
}

func emptyNotNull(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// SetNetworkSettings saves the fields that are given.
func (h *Handler) SetNetworkSettings(c *gin.Context) {
	var req struct {
		PublicURL      *string   `json:"publicUrl"`
		TrustedProxies *[]string `json:"trustedProxies"`
		AllowedOrigins *[]string `json:"allowedOrigins"`
	}
	refuse := func(err error) {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		refuse(err)
		return
	}
	save := map[string]interface{}{}
	if req.PublicURL != nil {
		v := strings.TrimSpace(*req.PublicURL)
		if v != "" {
			var err error
			if v, err = cleanOrigin(v); err != nil {
				refuse(fmt.Errorf("public URL: %w", err))
				return
			}
		}
		save[db.SettingPublicURL] = v
	}
	if req.TrustedProxies != nil {
		list, err := cleanProxies(*req.TrustedProxies)
		if err != nil {
			refuse(err)
			return
		}
		save[db.SettingTrustedProxies] = strings.Join(list, ",")
	}
	if req.AllowedOrigins != nil {
		var list []string
		for _, o := range *req.AllowedOrigins {
			if strings.TrimSpace(o) == "" {
				continue
			}
			o, err := cleanOrigin(o)
			if err != nil {
				refuse(fmt.Errorf("allowed origins: %w", err))
				return
			}
			list = append(list, o)
		}
		save[db.SettingAllowedOrigins] = strings.Join(list, ",")
	}
	for key, value := range save {
		if err := h.DB.SetSetting(c.Request.Context(), key, value.(string), c.GetString("userId")); err != nil {
			c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
			return
		}
	}
	network.refresh()
	h.auditLog(c, "set_network_settings", "platform", "network", "", "", "", save)
	c.JSON(http.StatusOK, gin.H{"status": "saved"})
}

// cleanOrigin accepts a web address with nothing after the host.
func cleanOrigin(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, ", \t\n") {
		return "", fmt.Errorf("%q must look like https://vesta.example.com", raw)
	}
	return strings.ToLower(raw), nil
}

func cleanProxies(in []string) ([]string, error) {
	var out []string
	for _, p := range in {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(p); err == nil {
			if prefix.Bits() == 0 {
				return nil, fmt.Errorf("%s is every address there is: anyone could then claim to be any client", p)
			}
		} else if _, err := netip.ParseAddr(p); err != nil {
			return nil, fmt.Errorf("%q is not an address or a range such as 10.42.0.0/16", p)
		}
		out = append(out, p)
	}
	return out, nil
}

// followPublicURL moves the public URL along with the dashboard's hostname, unless it was
// pointing somewhere else on purpose.
func (h *Handler) followPublicURL(c *gin.Context, before, after UIDomainSettings) {
	current := publicBaseURL()
	if current != "" && (before.Host == "" || !strings.EqualFold(hostOf(current), before.Host)) {
		return
	}
	if err := h.DB.SetSetting(c.Request.Context(), db.SettingPublicURL, after.url(), c.GetString("userId")); err != nil {
		log.Printf("[ui-domain] could not update the public URL: %v", err)
	}
	network.refresh()
}

func hostOf(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
