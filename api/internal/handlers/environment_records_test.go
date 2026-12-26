package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/git"
	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/services"
)

type obj = map[string]interface{}

func resource(kind, name string, labels, spec obj) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: obj{
		"apiVersion": "kubernetes.getvesta.sh/v1alpha1", "kind": kind,
		"metadata": obj{"name": name, "namespace": vestaSystemNS, "labels": labels},
		"spec":     spec,
	}}
}

func testProject(name string, envs ...interface{}) *unstructured.Unstructured {
	return resource("VestaProject", name, obj{}, obj{"team": "t", "environments": envs})
}

func testRecord(project, name, branch string, auto bool) *unstructured.Unstructured {
	return resource("VestaEnvironment", name, obj{
		"kubernetes.getvesta.sh/project": project, "kubernetes.getvesta.sh/environment": name,
	}, obj{"project": project, "branch": branch, "autoDeploy": auto})
}

func deploying(name, branch string) obj {
	return obj{"name": name, "branch": branch, "autoDeploy": true}
}

func newEnvHandler(t *testing.T, objects ...runtime.Object) *Handler {
	t.Helper()
	gin.SetMode(gin.TestMode)
	// Never connected to: every query fails, which audit logging and notifications tolerate.
	conn, err := sql.Open("postgres", "postgres://x@127.0.0.1:1/x?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	database := &db.DB{DB: conn}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			k8s.VestaProjectGVR:     "VestaProjectList",
			k8s.VestaEnvironmentGVR: "VestaEnvironmentList",
			k8s.VestaAppGVR:         "VestaAppList",
			k8s.VestaSecretGVR:      "VestaSecretList",
			k8s.VestaSecretStoreGVR: "VestaSecretStoreList",
			k8s.VestaLogDrainGVR:    "VestaLogDrainList",
			k8s.VestaMiddlewareGVR:  "VestaMiddlewareList",
			k8s.IngressGVR:          "IngressList",
		}, objects...)
	return &Handler{K8s: &k8s.Client{Dynamic: client}, DB: database, Notifier: services.NewNotifier(database)}
}

func call(t *testing.T, h *Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "developer"); c.Set("userId", "u") })
	r.POST("/projects/:projectId/environments", h.CreateEnvironment)
	r.PUT("/projects/:projectId/environments/:env", h.UpdateEnvironment)
	r.DELETE("/projects/:projectId/environments/:env", h.DeleteEnvironment)
	r.POST("/projects/:projectId/environments/:env/clone", h.CloneEnvironment)
	r.GET("/projects/:projectId/environments/:env/quota", h.GetEnvironmentQuota)
	r.PUT("/projects/:projectId/environments/:env/quota", h.SetEnvironmentQuota)
	r.POST("/apps/:appId/deploy", h.DeployApp)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// deployTargets is every project/environment a push to main would deploy.
func deployTargets(t *testing.T, h *Handler) []string {
	t.Helper()
	envs, err := h.pushEnvironments(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range envs {
		if e.deploysOn("refs/heads/main") {
			out = append(out, e.Project+"/"+e.Name)
		}
	}
	return out
}

func wantTargets(t *testing.T, h *Handler, want ...string) {
	t.Helper()
	if got := deployTargets(t, h); !reflect.DeepEqual(got, want) {
		t.Errorf("a push to main deploys %v, want %v", got, want)
	}
}

func getObj(t *testing.T, h *Handler, gvr schema.GroupVersionResource, name string) map[string]interface{} {
	t.Helper()
	o, err := h.K8s.Dynamic.Resource(gvr).Namespace(vestaSystemNS).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get %s: %v", name, err)
	}
	return o.Object
}

func TestTwoProjectsCanBothDeployAnEnvironmentOfTheSameName(t *testing.T) {
	h := newEnvHandler(t, testProject("shop"), testProject("blog"))
	for _, p := range []string{"shop", "blog"} {
		if w := call(t, h, "POST", "/projects/"+p+"/environments", `{"name":"dev","branch":"main","autoDeploy":true}`); w.Code != http.StatusCreated {
			t.Fatalf("create %s/dev: %d %s", p, w.Code, w.Body)
		}
	}
	wantTargets(t, h, "blog/dev", "shop/dev")
}

func TestExistingSingleProjectMatchesAsBefore(t *testing.T) {
	h := newEnvHandler(t,
		testProject("shop", deploying("dev", "main"), obj{"name": "production", "branch": "main"}),
		testRecord("shop", "dev", "main", true), testRecord("shop", "production", "main", false))
	before := getObj(t, h, k8s.VestaEnvironmentGVR, "dev")
	wantTargets(t, h, "shop/dev")
	if after := getObj(t, h, k8s.VestaEnvironmentGVR, "dev"); !reflect.DeepEqual(before, after) {
		t.Error("matching changed an existing record")
	}
}

func TestRecordsStillCountWhereTheProjectSaysNothing(t *testing.T) {
	h := newEnvHandler(t, testProject("shop", obj{"name": "dev"}),
		testRecord("shop", "dev", "main", true), testRecord("shop", "unlisted", "main", true))
	wantTargets(t, h, "shop/dev", "shop/unlisted")
}

func TestProjectSettingsWinOverARecordAnotherProjectOverwrote(t *testing.T) {
	h := newEnvHandler(t, testProject("shop", obj{"name": "production", "branch": "main"}),
		testRecord("shop", "production", "main", true))
	wantTargets(t, h)
}

func TestClonedEnvironmentDeploysOnPush(t *testing.T) {
	h := newEnvHandler(t, testProject("shop", deploying("dev", "main")), testRecord("shop", "dev", "main", true))
	if w := call(t, h, "POST", "/projects/shop/environments/dev/clone", `{"name":"qa"}`); w.Code != http.StatusCreated {
		t.Fatalf("clone: %d %s", w.Code, w.Body)
	}
	wantTargets(t, h, "shop/dev", "shop/qa")
}

func clashing(t *testing.T) *Handler {
	return newEnvHandler(t, testProject("shop", deploying("dev", "main")), testProject("blog", deploying("dev", "main")),
		testRecord("shop", "dev", "main", true))
}

func TestDeletingOneProjectsEnvironmentLeavesTheOthers(t *testing.T) {
	h := clashing(t)
	if w := call(t, h, "DELETE", "/projects/blog/environments/dev", ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	getObj(t, h, k8s.VestaEnvironmentGVR, "dev")
	wantTargets(t, h, "shop/dev")

	if w := call(t, h, "DELETE", "/projects/shop/environments/dev", ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete own: %d %s", w.Code, w.Body)
	}
	if _, err := h.K8s.GetResource(context.Background(), k8s.VestaEnvironmentGVR, vestaSystemNS, "dev"); err == nil {
		t.Error("a project's own record must still be deleted with its environment")
	}
	wantTargets(t, h)
}

func TestUpdatingOneProjectsEnvironmentLeavesTheOthers(t *testing.T) {
	h := clashing(t)
	before := getObj(t, h, k8s.VestaEnvironmentGVR, "dev")
	if w := call(t, h, "PUT", "/projects/blog/environments/dev", `{"autoDeploy":false,"branch":"next"}`); w.Code != http.StatusOK {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	if after := getObj(t, h, k8s.VestaEnvironmentGVR, "dev"); !reflect.DeepEqual(before, after) {
		t.Error("updating blog/dev changed shop's record")
	}
	wantTargets(t, h, "shop/dev")

	if w := call(t, h, "PUT", "/projects/shop/environments/dev", `{"autoDeploy":false}`); w.Code != http.StatusOK {
		t.Fatalf("update own: %d %s", w.Code, w.Body)
	}
	if auto, _, _ := unstructured.NestedBool(getObj(t, h, k8s.VestaEnvironmentGVR, "dev"), "spec", "autoDeploy"); auto {
		t.Error("a project's own record must still be updated")
	}
}

func TestQuotaIsNotReadFromOrWrittenToAnotherProject(t *testing.T) {
	h := clashing(t)
	if w := call(t, h, "PUT", "/projects/shop/environments/dev/quota", `{"requestsCpu":"4"}`); w.Code != http.StatusOK {
		t.Fatalf("own quota: %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "PUT", "/projects/blog/environments/dev/quota", `{"requestsCpu":"1"}`); w.Code != http.StatusConflict {
		t.Errorf("other project's quota: got %d, want 409", w.Code)
	}
	if w := call(t, h, "GET", "/projects/blog/environments/dev/quota", ""); w.Code != http.StatusNotFound {
		t.Errorf("reading it: got %d %s, want 404", w.Code, w.Body)
	}
	if cpu, _, _ := unstructured.NestedString(getObj(t, h, k8s.VestaEnvironmentGVR, "dev"), "spec", "quota", "requestsCpu"); cpu != "4" {
		t.Errorf("shop's quota is now %q, want 4", cpu)
	}
}

// Production deploys through this call, so it must not depend on environment records or
// touch anything but the one tag.
func TestAPIDeployChangesOnlyTheTargetEnvironmentsTag(t *testing.T) {
	app := func(prodTag string) *unstructured.Unstructured {
		return resource("VestaApp", "web", obj{"kubernetes.getvesta.sh/project": "blog"}, obj{
			"project": "blog", "image": obj{"repository": "ghcr.io/acme/web", "tag": "v1"},
			"environments": []interface{}{
				obj{"name": "dev", "image": obj{"tag": "v1"}},
				obj{"name": "production", "replicas": int64(3), "image": obj{"tag": prodTag, "pullPolicy": "Always"}},
			}})
	}
	h := newEnvHandler(t, app("v1"), testRecord("shop", "production", "main", true))
	record := getObj(t, h, k8s.VestaEnvironmentGVR, "production")

	if w := call(t, h, "POST", "/apps/web/deploy", `{"environment":"production","tag":"v2"}`); w.Code != http.StatusAccepted {
		t.Fatalf("deploy: %d %s", w.Code, w.Body)
	}
	if got, want := getObj(t, h, k8s.VestaAppGVR, "web")["spec"], app("v2").Object["spec"]; !reflect.DeepEqual(got, want) {
		t.Errorf("spec after deploy:\n got %v\nwant %v", got, want)
	}
	if !reflect.DeepEqual(record, getObj(t, h, k8s.VestaEnvironmentGVR, "production")) {
		t.Error("an API deploy touched an environment record")
	}
}

// Runs the dispatcher itself: a push must roll out the second project's app, and skip an
// app on the same repository that is not deployed to that environment.
func TestPushRollsOutTheSecondProjectsApp(t *testing.T) {
	gitApp := func(name, env string) *unstructured.Unstructured {
		return resource("VestaApp", name, obj{"kubernetes.getvesta.sh/project": "blog"}, obj{
			"project": "blog", "image": obj{"repository": "ghcr.io/acme/web"},
			"git":          obj{"provider": "github", "repository": "acme/web"},
			"environments": []interface{}{obj{"name": env}},
		})
	}
	h := newEnvHandler(t, testProject("shop", deploying("dev", "main")), testProject("blog", deploying("dev", "main")),
		testRecord("shop", "dev", "main", true), gitApp("web", "dev"), gitApp("web-prod", "production"))

	// The builder patches apps over REST rather than through the dynamic client.
	var patched []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch && !strings.HasSuffix(r.URL.Path, "/status") {
			body, _ := io.ReadAll(r.Body)
			patched = append(patched, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]+" "+string(body))
		}
		io.WriteString(w, `{"spec":{"environments":[{"name":"dev"}]}}`)
	}))
	defer api.Close()
	clientset, err := kubernetes.NewForConfig(&rest.Config{Host: api.URL})
	if err != nil {
		t.Fatal(err)
	}
	h.Builder = services.NewBuilder(clientset, h.DB, h.Notifier)

	repo, err := git.ParseRepoRef("github", "", "acme/web")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/webhooks/github", nil)
	h.dispatchPush(c, &git.PushEvent{Repo: repo, Ref: "refs/heads/main", Branch: "main", CommitSHA: "abcdef1234567890"},
		git.Connection{}, "", time.Now())

	want := []string{`web [{"op":"add","path":"/spec/environments/0/image","value":{"tag":"abcdef12"}}]`}
	if !reflect.DeepEqual(patched, want) {
		t.Errorf("patched %q, want %q (response %s)", patched, want, w.Body)
	}
}

func TestAppInEnvironment(t *testing.T) {
	listed := obj{"spec": obj{"environments": []interface{}{obj{"name": "dev"}}}}
	if !appInEnvironment(listed, "dev") || appInEnvironment(listed, "production") {
		t.Error("an app that lists environments is only in those")
	}
	if !appInEnvironment(obj{"spec": obj{}}, "production") {
		t.Error("an app that lists none inherits all of its project's")
	}
}

func TestUpgradeLogNamesOnlyNewlyDeployingEnvironments(t *testing.T) {
	h := newEnvHandler(t,
		testProject("shop", deploying("dev", "main")),
		testProject("blog", obj{"name": "dev", "branch": "main", "autoDeploy": true, "requireApproval": true}, obj{"name": "off", "branch": "main"}),
		testRecord("shop", "dev", "main", true))
	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	h.LogNewlyDeployingEnvironments(context.Background())
	log.SetOutput(orig)
	out := buf.String()
	if !strings.Contains(out, "blog/dev") || !strings.Contains(out, "requiring approval") ||
		strings.Contains(out, "shop/dev") || strings.Contains(out, "blog/off") {
		t.Errorf("unexpected log:\n%s", out)
	}
}
