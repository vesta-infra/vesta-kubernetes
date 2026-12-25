package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"

	"kubernetes.getvesta.sh/api/internal/middleware"
)

// Whatever way a token arrives, the handler must get it and no log line may show it.
func TestTokensStayOutOfTheLogs(t *testing.T) {
	const secret = "eyJhbGci.s3cret-part.sig_nature"
	var logs bytes.Buffer
	out, errOut, mode := gin.DefaultWriter, gin.DefaultErrorWriter, gin.Mode()
	gin.DefaultWriter, gin.DefaultErrorWriter = &logs, &logs
	gin.SetMode(gin.DebugMode) // what the chart runs; panics print the request
	defer func() {
		gin.DefaultWriter, gin.DefaultErrorWriter = out, errOut
		gin.SetMode(mode)
	}()

	r := newRouter()
	var auth, query, protocols string
	record := func(c *gin.Context) {
		auth = c.GetHeader("Authorization")
		query = c.Request.URL.RawQuery
		protocols = c.GetHeader("Sec-WebSocket-Protocol")
	}
	r.GET("/ok", record)
	r.GET("/panic", func(c *gin.Context) { record(c); panic("boom") })

	for _, tc := range []struct {
		name, target, authorization, protocol string
		wantAuth, wantQuery, wantProtocol     string
	}{
		{"query", "?environment=a%20b&token=" + secret + "&tail=5", "", "", "Bearer " + secret, "environment=a%20b&tail=5", ""},
		{"escaped name", "?t%6Fken=" + secret, "", "", "Bearer " + secret, "", ""},
		{"repeated", "?token=" + secret + "&token=" + secret, "", "", "Bearer " + secret, "", ""},
		{"websocket", "?pod=x", "", "vesta, vesta.token." + secret, "Bearer " + secret, "pod=x", "vesta"},
		{"header wins", "?token=" + secret, "Bearer other", "", "Bearer other", "", ""},
		{"no token", "?a=1&b=%zz;c", "", "chat", "", "a=1&b=%zz;c", "chat"},
	} {
		for _, path := range []string{"/ok", "/panic", "/missing"} {
			t.Run(tc.name+path, func(t *testing.T) {
				logs.Reset()
				auth, query, protocols = "", "", ""
				req := httptest.NewRequest(http.MethodGet, path+tc.target, nil)
				if tc.authorization != "" {
					req.Header.Set("Authorization", tc.authorization)
				}
				if tc.protocol != "" {
					req.Header.Set("Sec-WebSocket-Protocol", tc.protocol)
				}
				r.ServeHTTP(httptest.NewRecorder(), req)

				if !strings.Contains(logs.String(), path) {
					t.Fatalf("request was not logged: %q", logs.String())
				}
				if strings.Contains(logs.String(), "s3cret") {
					t.Errorf("token logged: %s", logs.String())
				}
				if path == "/missing" {
					return
				}
				if auth != tc.wantAuth || query != tc.wantQuery || protocols != tc.wantProtocol {
					t.Errorf("handler got auth %q, query %q, protocol %q", auth, query, protocols)
				}
			})
		}
	}
}

// Browsers drop a WebSocket whose server does not answer with an offered subprotocol.
func TestWebSocketProtocolIsAnswered(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := newRouter()
	up := websocket.Upgrader{Subprotocols: []string{middleware.WebSocketProtocol}}
	r.GET("/ws", func(c *gin.Context) {
		conn, err := up.Upgrade(c.Writer, c.Request, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, []byte(c.GetHeader("Authorization")))
	})
	srv := httptest.NewServer(r)
	defer srv.Close()

	d := websocket.Dialer{Subprotocols: []string{"vesta", "vesta.token.abc"}}
	conn, _, err := d.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, msg, err := conn.ReadMessage()
	if err != nil || string(msg) != "Bearer abc" || conn.Subprotocol() != "vesta" {
		t.Errorf("got %q, protocol %q, %v", msg, conn.Subprotocol(), err)
	}
}
