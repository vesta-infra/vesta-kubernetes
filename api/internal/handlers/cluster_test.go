package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/k8s"
)

type apiCall struct{ Method, URL, Token, Accept, Body string }

// clusterFixture is a Kubernetes API that remembers what it was asked, and by whom.
type clusterFixture struct {
	h     *Handler
	mu    sync.Mutex
	calls []apiCall
}

func (f *clusterFixture) seen(method, part string) *apiCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.calls {
		if f.calls[i].Method == method && strings.Contains(f.calls[i].URL, part) {
			return &f.calls[i]
		}
	}
	return nil
}

const secretJSON = `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"s","namespace":"ns1","uid":"u1","resourceVersion":"7",
 "annotations":{"kubectl.kubernetes.io/last-applied-configuration":"{\"data\":{\"password\":\"aHVudGVyMg==\"}}"},"managedFields":[{"manager":"x"}]},
 "data":{"password":"aHVudGVyMg=="}}`

func newClusterFixture(t *testing.T, enabled bool) *clusterFixture {
	t.Helper()
	f := &clusterFixture{h: newEnvHandler(t)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, apiCall{r.Method, r.URL.String(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), r.Header.Get("Accept"), string(body)})
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/token"):
			w.WriteHeader(201)
			fmt.Fprintf(w, `{"apiVersion":"authentication.k8s.io/v1","kind":"TokenRequest","status":{"token":"wide","expirationTimestamp":%q}}`,
				time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case strings.Contains(r.URL.Path, "/nodes"):
			fmt.Fprint(w, `{"kind":"Table","apiVersion":"meta.k8s.io/v1","metadata":{"continue":"more"},
 "columnDefinitions":[{"name":"Name","type":"string","priority":0},{"name":"Internal-IP","type":"string","priority":1}],
 "rows":[{"cells":["node-1","10.0.0.1"],"object":{"kind":"PartialObjectMetadata","metadata":{"name":"node-1","annotations":{"x":"leak"}}}}]}`)
		case strings.HasSuffix(r.URL.Path, "/pods") && r.Method == "POST":
			var pod map[string]interface{}
			_ = json.Unmarshal(body, &pod)
			pod["metadata"].(map[string]interface{})["name"] = "vesta-terminal-1"
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(pod)
		case strings.HasSuffix(r.URL.Path, "/denied"):
			w.WriteHeader(403)
			fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"no you may not","reason":"Forbidden","code":403}`)
		case strings.HasSuffix(r.URL.Path, "/pods"):
			fmt.Fprint(w, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"stale"},"status":{"phase":"Failed"}},{"metadata":{"name":"live"},"status":{"phase":"Running"}}]}`)
		case r.Method == "PUT":
			_, _ = w.Write(body)
		default:
			fmt.Fprint(w, secretJSON)
		}
	}))
	t.Cleanup(srv.Close)
	config := &rest.Config{Host: srv.URL, BearerToken: "narrow", ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	cs, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	if enabled {
		t.Setenv("VESTA_CLUSTER_ACCESS_SERVICE_ACCOUNT", "vesta-cluster-access")
	}
	f.h.Cluster = k8s.NewClusterAccess(&k8s.Client{Clientset: cs, Config: config}, "vesta-system")
	return f
}

func (f *clusterFixture) call(user, method, target, unlock, body string) *httptest.ResponseRecorder {
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("userId", user) })
	r.GET("/access", f.h.GetClusterAccess)
	g := r.Group("", f.h.ClusterAdmin)
	g.GET("/objects", f.h.ListClusterObjects)
	g.GET("/object", f.h.GetClusterObject)
	g.PUT("/object", f.h.UpdateClusterObject)
	g.DELETE("/object", f.h.DeleteClusterObject)
	g.POST("/terminal", f.h.CreateClusterTerminal)
	g.GET("/terminal/ws", f.h.ClusterTerminalWS)
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if unlock != "" {
		req.Header.Set(ClusterUnlockHeader, unlock)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestClusterAccessIsOffByDefault(t *testing.T) {
	f := newClusterFixture(t, false)
	if w := f.call("u", "GET", "/access", "", ""); !strings.Contains(w.Body.String(), `"enabled":false`) {
		t.Errorf("access: %s", w.Body)
	}
	if w := f.call("u", "GET", "/objects?version=v1&resource=nodes", "", ""); w.Code != 404 {
		t.Errorf("reachable while off: %d %s", w.Code, w.Body)
	}
	if len(f.calls) != 0 {
		t.Errorf("the cluster was contacted: %v", f.calls)
	}
	// The development switch must not work inside a cluster.
	t.Setenv("VESTA_CLUSTER_ACCESS_OWN_CREDENTIALS", "true")
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	if k8s.NewClusterAccess(&k8s.Client{}, "x").Enabled() {
		t.Error("enabled inside a cluster without the chart")
	}
}

// The wide identity does the cluster work, and the everyday one only asks for its token.
func TestClusterClientUsesASeparateIdentity(t *testing.T) {
	f := newClusterFixture(t, true)
	for i := 0; i < 2; i++ {
		client, err := f.h.Cluster.Client(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := clusterObjects(client, k8s.ConfigMapGVR, "n").Get(context.Background(), "s", metav1.GetOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if c := f.seen("POST", "/namespaces/vesta-system/serviceaccounts/vesta-cluster-access/token"); c == nil || c.Token != "narrow" {
		t.Errorf("token request: %+v", c)
	}
	if c := f.seen("GET", "/configmaps/s"); c == nil || c.Token != "wide" {
		t.Errorf("cluster request: %+v", c)
	}
	if len(f.calls) != 3 {
		t.Errorf("the token was not reused: %v", f.calls)
	}
}

func TestSecretValuesAreHidden(t *testing.T) {
	o := &unstructured.Unstructured{}
	if err := json.Unmarshal([]byte(secretJSON), &o.Object); err != nil {
		t.Fatal(err)
	}
	hideSecretValues(o)
	if text := fmt.Sprint(o.Object); strings.Contains(text, "aHVudGVyMg") || !strings.Contains(text, "password") {
		t.Errorf("%s", text)
	}
	v := &unstructured.Unstructured{Object: obj{"spec": obj{"data": obj{"key": "plain"}}}}
	hideSecretValues(v)
	if strings.Contains(fmt.Sprint(v.Object), "plain") {
		t.Errorf("VestaSecret: %v", v.Object)
	}
}

func TestClusterTargetsStayInsideTheirPath(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, q := range []string{"resource=nodes", "version=v1", "version=v1&resource=pods/exec", "version=..&resource=nodes",
		"version=v1&resource=pods&namespace=a%2Fb", "version=v1&resource=pods&name=x%2Fexec", "version=v1&resource=pods&name=.."} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/?"+q, nil)
		if _, _, _, ok := clusterTarget(c); ok {
			t.Errorf("accepted %s", q)
		}
	}
}

// Needs a real Postgres: the point is what the database says about roles and unlocks.
func TestClusterAccessChecksWhoIsAsking(t *testing.T) {
	url := os.Getenv("VESTA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set VESTA_TEST_DATABASE_URL to run this against a throwaway Postgres")
	}
	f := newClusterFixture(t, true)
	database, err := db.New(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	f.h.DB = database
	ctx := context.Background()
	user := func(name, role string) string {
		name = fmt.Sprintf("%s-%d", name, time.Now().UnixNano())
		u, err := database.CreateUser(ctx, name+"@test.invalid", name, "pw-pw-pw-pw", name, role)
		if err != nil {
			t.Fatal(err)
		}
		return u.ID
	}
	admin, other, dev := user("admin", "admin"), user("other", "admin"), user("dev", "developer")
	unlock := func(id string, ttl time.Duration) string {
		u, err := database.CreateClusterUnlock(ctx, id, time.Now().Add(ttl))
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	good := unlock(admin, time.Hour)
	const secret = "/object?version=v1&resource=secrets&namespace=ns1&name=s"

	if w := f.call(dev, "GET", "/objects?version=v1&resource=nodes", "", ""); w.Code != 403 {
		t.Errorf("someone who is no longer an admin: %d", w.Code)
	}
	w := f.call(admin, "GET", "/objects?version=v1&resource=nodes", "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"name":"node-1"`) || !strings.Contains(w.Body.String(), `"wide":true`) ||
		!strings.Contains(w.Body.String(), `"continue":"more"`) || strings.Contains(w.Body.String(), "leak") {
		t.Errorf("nodes: %d %s", w.Code, w.Body)
	}
	if c := f.seen("GET", "/api/v1/nodes"); c == nil || !strings.Contains(c.Accept, "as=Table") {
		t.Errorf("%+v", c)
	}

	if w := f.call(admin, "GET", secret, "", ""); w.Code != 200 || strings.Contains(w.Body.String(), "aHVudGVyMg") || !strings.Contains(w.Body.String(), `"hidden":true`) {
		t.Errorf("secret before unlocking: %d %s", w.Code, w.Body)
	}
	if w := f.call(admin, "GET", secret+"&reveal=true", good, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "aHVudGVyMg") || strings.Contains(w.Body.String(), "managedFields") {
		t.Errorf("revealed: %d %s", w.Code, w.Body)
	}
	if w := f.call(admin, "GET", "/object?version=v1&resource=secrets&namespace=ns1&name=denied", "", ""); w.Code != 403 || !strings.Contains(w.Body.String(), "no you may not") {
		t.Errorf("the cluster's own refusal is lost: %d %s", w.Code, w.Body)
	}

	if w := f.call(admin, "GET", "/objects?version=v1&resource=denied", "", ""); w.Code != 403 || !strings.Contains(w.Body.String(), "no you may not") {
		t.Errorf("the same, for a list: %d %s", w.Code, w.Body)
	}

	edited := `{"yaml":"apiVersion: v1\nkind: Secret\nmetadata: {name: s, namespace: ns1, resourceVersion: '7'}\ndata: {password: bmV3}\n"}`
	for name, bad := range map[string]string{"none": "", "nonsense": "zzz", "expired": unlock(admin, -time.Minute), "someone else's": unlock(other, time.Hour)} {
		for _, w := range []*httptest.ResponseRecorder{
			f.call(admin, "GET", secret+"&reveal=true", bad, ""), f.call(admin, "PUT", secret, bad, edited),
			f.call(admin, "DELETE", secret, bad, ""), f.call(admin, "POST", "/terminal", bad, ""),
		} {
			if w.Code != 403 || !strings.Contains(w.Body.String(), "cluster_locked") {
				t.Errorf("unlock %s: %d %s", name, w.Code, w.Body)
			}
		}
	}
	if f.seen("PUT", "") != nil || f.seen("DELETE", "") != nil || f.seen("POST", "/pods") != nil {
		t.Fatal("changed something while locked")
	}

	for name, y := range map[string]string{
		"renamed":       `{apiVersion: v1, kind: Secret, metadata: {name: t, namespace: ns1, resourceVersion: '7'}}`,
		"moved":         `{apiVersion: v1, kind: Secret, metadata: {name: s, namespace: m, resourceVersion: '7'}}`,
		"no version":    `{apiVersion: v1, kind: Secret, metadata: {name: s, namespace: ns1}}`,
		"hidden values": `{apiVersion: v1, kind: Secret, metadata: {name: s, namespace: ns1, resourceVersion: '7'}, data: {password: <hidden>}}`,
		"no kind":       `metadata: {name: s, namespace: ns1, resourceVersion: '7'}`,
		"not an object": `- a`,
		"broken":        `a: [`,
	} {
		body, _ := json.Marshal(map[string]string{"yaml": y})
		if w := f.call(admin, "PUT", secret, good, string(body)); w.Code != 400 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if w := f.call(admin, "PUT", secret, good, edited); w.Code != 200 || f.seen("PUT", "/namespaces/ns1/secrets/s") == nil {
		t.Errorf("update: %d %s", w.Code, w.Body)
	}
	if w := f.call(admin, "DELETE", "/object?version=v1&resource=secrets&namespace=ns1", good, ""); w.Code != 400 {
		t.Errorf("delete without a name: %d", w.Code)
	}
	if w := f.call(admin, "DELETE", secret+"&uid=u1", good, ""); w.Code != 204 {
		t.Errorf("delete: %d %s", w.Code, w.Body)
	}
	if c := f.seen("DELETE", "/secrets/s"); c == nil || !strings.Contains(c.Body, `"uid":"u1"`) {
		t.Errorf("delete does not pin the object: %+v", c)
	}

	if w := f.call(admin, "POST", "/terminal", good, ""); w.Code != 201 || !strings.Contains(w.Body.String(), "vesta-terminal-1") {
		t.Errorf("terminal: %d %s", w.Code, w.Body)
	}
	var pod corev1.Pod
	_ = json.Unmarshal([]byte(f.seen("POST", "/pods").Body), &pod)
	if pod.Spec.ServiceAccountName != "vesta-cluster-access" || pod.Spec.ActiveDeadlineSeconds == nil || pod.Labels[clusterTerminalUser] != admin {
		t.Errorf("terminal pod: %+v", pod)
	}
	if f.seen("DELETE", "/pods/stale") == nil || f.seen("DELETE", "/pods/live") != nil {
		t.Error("should clean up finished terminals and leave running ones")
	}
	// The fixture's object is not a terminal, let alone this user's.
	if w := f.call(admin, "GET", "/terminal/ws?pod=api", "", ""); w.Code != 404 {
		t.Errorf("connected to an arbitrary pod: %d", w.Code)
	}
}
