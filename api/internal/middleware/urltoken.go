package middleware

import (
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
)

// WebSocketProtocol is the subprotocol Vesta's WebSockets answer with. A browser cannot
// set an Authorization header on a WebSocket, so the UI offers this together with a second
// entry, webSocketTokenPrefix followed by its token.
const WebSocketProtocol = "vesta"

const webSocketTokenPrefix = "vesta.token."

// TokenToHeader moves a token sent with a WebSocket, or as ?token=, into the
// Authorization header and removes it from where it was. It must run before the request
// logger and the panic handler: both print the URL, and the panic handler prints every
// header except Authorization.
//
// ?token= is still accepted for older clients, but proxies in front of Vesta may log it.
func TokenToHeader() gin.HandlerFunc {
	return func(c *gin.Context) {
		r := c.Request
		token := takeProtocolToken(c)

		query, queryToken := takeQueryToken(r.URL.RawQuery)
		if query != r.URL.RawQuery {
			r.URL.RawQuery = query
			// The panic handler prints RequestURI rather than URL.
			r.RequestURI = r.URL.RequestURI()
		}
		if token == "" {
			token = queryToken
		}

		if token != "" && r.Header.Get("Authorization") == "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		c.Next()
	}
}

func takeProtocolToken(c *gin.Context) (token string) {
	const header = "Sec-Websocket-Protocol"
	offered := strings.Join(c.Request.Header.Values(header), ",")
	if !strings.Contains(offered, webSocketTokenPrefix) {
		return ""
	}
	var kept []string
	for _, p := range strings.Split(offered, ",") {
		p = strings.TrimSpace(p)
		if t, ok := strings.CutPrefix(p, webSocketTokenPrefix); ok {
			if token == "" {
				token = t
			}
		} else if p != "" {
			kept = append(kept, p)
		}
	}
	c.Request.Header.Del(header)
	if len(kept) > 0 {
		c.Request.Header.Set(header, strings.Join(kept, ", "))
	}
	return token
}

// takeQueryToken works on the raw text so that every other parameter reaches the handler
// exactly as it was sent.
func takeQueryToken(raw string) (rest, token string) {
	if raw == "" {
		return raw, ""
	}
	var kept []string
	for _, pair := range strings.Split(raw, "&") {
		key, value, _ := strings.Cut(pair, "=")
		if name, err := url.QueryUnescape(key); err != nil || name != "token" {
			kept = append(kept, pair)
			continue
		}
		if v, err := url.QueryUnescape(value); err == nil && token == "" {
			token = v
		}
	}
	return strings.Join(kept, "&"), token
}
