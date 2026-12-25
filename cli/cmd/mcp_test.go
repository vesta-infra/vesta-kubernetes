package cmd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type recordedRequest struct {
	Method, URI, Auth, Body string
}

// fakeVesta stands in for the API: it records each request and answers 200 with a
// small JSON body, or 403 for paths under /forbidden.
func fakeVesta(t *testing.T) (*httptest.Server, func() []recordedRequest) {
	t.Helper()
	var mu sync.Mutex
	var seen []recordedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, recordedRequest{r.Method, r.URL.RequestURI(), r.Header.Get("Authorization"), string(body)})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/forbidden") {
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"code":403,"message":"API key missing required scope: read"}`))
			return
		}
		w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []recordedRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]recordedRequest(nil), seen...)
	}
}

func connect(t *testing.T, allowWrites bool) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	serverT, clientT := mcp.NewInMemoryTransports()
	ss, err := newMCPServer(allowWrites).Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	return names
}

func callTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

func resultText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func useAPI(t *testing.T, url string) {
	t.Helper()
	oldURL, oldToken := apiURL, apiToken
	apiURL, apiToken = url, "test-token"
	t.Cleanup(func() { apiURL, apiToken = oldURL, oldToken })
}

func TestMCPWriteToolsHiddenByDefault(t *testing.T) {
	readOnly := toolNames(t, connect(t, false))
	want := []string{"diagnose_app", "get_app", "get_logs", "get_metrics", "list_apps", "list_deployments", "list_projects"}
	if strings.Join(readOnly, ",") != strings.Join(want, ",") {
		t.Fatalf("read-only tools = %v, want %v", readOnly, want)
	}

	withWrites := toolNames(t, connect(t, true))
	for _, w := range []string{"deploy", "rollback", "restart", "scale"} {
		found := false
		for _, n := range withWrites {
			found = found || n == w
		}
		if !found {
			t.Errorf("--allow-writes: tool %q missing from %v", w, withWrites)
		}
	}
}

func TestMCPReadToolsCallTheRightEndpoints(t *testing.T) {
	srv, requests := fakeVesta(t)
	useAPI(t, srv.URL)
	cs := connect(t, false)

	cases := []struct {
		tool    string
		args    map[string]any
		wantURI string
	}{
		{"list_projects", map[string]any{}, "/api/v1/projects"},
		{"list_apps", map[string]any{}, "/api/v1/apps"},
		{"list_apps", map[string]any{"projectId": "shop"}, "/api/v1/projects/shop/apps"},
		{"get_app", map[string]any{"appId": "web"}, "/api/v1/apps/web"},
		{"list_deployments", map[string]any{"appId": "web"}, "/api/v1/apps/web/deployments"},
		{"diagnose_app", map[string]any{"appId": "web", "environment": "production"}, "/api/v1/apps/web/diagnostics?environment=production"},
		{"get_logs", map[string]any{"appId": "web", "environment": "staging"}, "/api/v1/apps/web/logs?environment=staging&tail=200"},
		{"get_logs", map[string]any{"appId": "web", "environment": "staging", "tail": 99999, "previous": true},
			"/api/v1/apps/web/logs?environment=staging&previous=true&tail=1000"},
		{"get_metrics", map[string]any{"appId": "a/b", "environment": "staging"}, "/api/v1/apps/a%2Fb/metrics?environment=staging"},
	}
	for _, c := range cases {
		res := callTool(t, cs, c.tool, c.args)
		if res.IsError {
			t.Errorf("%s: unexpected tool error: %s", c.tool, resultText(res))
			continue
		}
		if got := resultText(res); got != `{"ok":true}` {
			t.Errorf("%s: result = %q", c.tool, got)
		}
		reqs := requests()
		last := reqs[len(reqs)-1]
		if last.Method != "GET" || last.URI != c.wantURI {
			t.Errorf("%s: requested %s %s, want GET %s", c.tool, last.Method, last.URI, c.wantURI)
		}
		if last.Auth != "Bearer test-token" {
			t.Errorf("%s: Authorization = %q", c.tool, last.Auth)
		}
	}
}

func TestMCPWriteToolsSendTheRightBodies(t *testing.T) {
	srv, requests := fakeVesta(t)
	useAPI(t, srv.URL)
	cs := connect(t, true)

	cases := []struct {
		tool     string
		args     map[string]any
		wantURI  string
		wantBody map[string]any
	}{
		{"deploy", map[string]any{"appId": "web", "environment": "staging", "tag": "v2"}, "/api/v1/apps/web/deploy",
			map[string]any{"environment": "staging", "tag": "v2", "type": "image", "reason": ""}},
		{"rollback", map[string]any{"appId": "web", "environment": "staging", "version": 3}, "/api/v1/apps/web/rollback",
			map[string]any{"environment": "staging", "version": float64(3), "reason": ""}},
		{"restart", map[string]any{"appId": "web", "environment": "staging"}, "/api/v1/apps/web/restart",
			map[string]any{"environment": "staging"}},
		{"scale", map[string]any{"appId": "web", "environment": "staging", "replicas": 2}, "/api/v1/apps/web/scale",
			map[string]any{"environment": "staging", "replicas": float64(2)}},
	}
	for _, c := range cases {
		if res := callTool(t, cs, c.tool, c.args); res.IsError {
			t.Errorf("%s: unexpected tool error: %s", c.tool, resultText(res))
			continue
		}
		reqs := requests()
		last := reqs[len(reqs)-1]
		if last.Method != "POST" || last.URI != c.wantURI {
			t.Errorf("%s: requested %s %s, want POST %s", c.tool, last.Method, last.URI, c.wantURI)
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(last.Body), &body); err != nil {
			t.Fatalf("%s: body %q: %v", c.tool, last.Body, err)
		}
		gotJSON, _ := json.Marshal(body)
		wantJSON, _ := json.Marshal(c.wantBody)
		if string(gotJSON) != string(wantJSON) {
			t.Errorf("%s: body = %s, want %s", c.tool, gotJSON, wantJSON)
		}
	}
}

func TestMCPErrorsBecomeToolErrors(t *testing.T) {
	srv, requests := fakeVesta(t)
	useAPI(t, srv.URL)
	cs := connect(t, true)

	// An API refusal reaches the model with the server's message.
	res := callTool(t, cs, "get_app", map[string]any{"appId": "forbidden"})
	if !res.IsError || !strings.Contains(resultText(res), "missing required scope") {
		t.Errorf("API 403: IsError=%v text=%q", res.IsError, resultText(res))
	}

	// Bad input is refused before any request is made.
	before := len(requests())
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"get_logs", map[string]any{"appId": "web"}},
		{"scale", map[string]any{"appId": "web", "replicas": 0}},
		{"rollback", map[string]any{"appId": "web", "environment": "staging", "version": 0}},
	} {
		if res := callTool(t, cs, c.tool, c.args); !res.IsError {
			t.Errorf("%s %v: expected a tool error", c.tool, c.args)
		}
	}
	if after := len(requests()); after != before {
		t.Errorf("invalid input still reached the API (%d requests)", after-before)
	}
}
