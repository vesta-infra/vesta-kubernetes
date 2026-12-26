package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/git"
	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/services"
)

// fakeRepo is a git host holding one branch.
type fakeRepo struct {
	git.Provider
	sha   string
	files map[string][]byte
	reads int
	err   error
}

func (f *fakeRepo) Kind() string { return "github" }
func (f *fakeRepo) Head(_ context.Context, _ git.Connection, _ git.RepoRef, branch string) (string, error) {
	if f.err == nil && branch != "main" {
		return "", fmt.Errorf("branch %q was not found", branch)
	}
	return f.sha, f.err
}
func (f *fakeRepo) YAMLFiles(context.Context, git.Connection, git.RepoRef, string, string) (map[string][]byte, error) {
	f.reads++
	return f.files, nil
}

// commit replaces the repository's contents; each argument is "name: spec".
func (f *fakeRepo) commit(apps ...string) {
	f.sha, f.files = f.sha+"x", map[string][]byte{}
	for _, a := range apps {
		name, spec, _ := strings.Cut(a, ": ")
		f.files[name+".yaml"] = []byte("apiVersion: " + vestaV1 + "\nkind: VestaApp\nmetadata: {name: " + name + "}\nspec: " + spec)
	}
}

type configLab struct {
	t       *testing.T
	h       *Handler
	repo    *fakeRepo
	project string
	id      string
}

func newConfigLab(t *testing.T) *configLab {
	url := os.Getenv("VESTA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set VESTA_TEST_DATABASE_URL to run this against a throwaway Postgres")
	}
	d, err := db.New(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	project := fmt.Sprintf("shop%d", time.Now().UnixNano())
	h := backupHandler(d,
		clusterObj(vestaV1, "VestaProject", vestaSystemNS, project, obj{"spec": obj{"environments": []interface{}{obj{"name": "prod"}, obj{"name": "dev"}}}}),
		labelled(clusterObj(vestaV1, "VestaApp", vestaSystemNS, "taken", obj{"spec": obj{"project": "other"}}), "kubernetes.getvesta.sh/project", "other"),
		labelled(clusterObj(vestaV1, "VestaApp", vestaSystemNS, "web", obj{"spec": obj{"project": project,
			"image": obj{"repository": "web"}, "runtime": obj{"port": int64(80)}, "sleep": obj{"enabled": true},
			"environments": []interface{}{obj{"name": "prod", "replicas": int64(1), "image": obj{"tag": "v1"}}}}}), "kubernetes.getvesta.sh/project", project))
	// The simulated cluster has no schema, so the one check that needs it is played here.
	for _, verb := range []string{"create", "update"} {
		h.K8s.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor(verb, "vestaapps", func(a k8stesting.Action) (bool, runtime.Object, error) {
			var o runtime.Object
			var dry []string
			var strict string
			switch x := a.(type) {
			case k8stesting.CreateActionImpl:
				o, dry, strict = x.Object, x.CreateOptions.DryRun, x.CreateOptions.FieldValidation
			case k8stesting.UpdateActionImpl:
				o, dry, strict = x.Object, x.UpdateOptions.DryRun, x.UpdateOptions.FieldValidation
			}
			raw, _ := json.Marshal(o)
			if strict == metav1.FieldValidationStrict && strings.Contains(string(raw), "replicsa") {
				return true, nil, fmt.Errorf(`strict decoding error: unknown field "spec.environments[0].replicsa"`)
			}
			return len(dry) > 0, o, nil
		})
	}
	repo := &fakeRepo{sha: "c"}
	h.GitProviders = git.NewRegistry(repo)
	h.Notifier = services.NewNotifier(d)
	return &configLab{t: t, h: h, repo: repo, project: project}
}

func (l *configLab) call(fn gin.HandlerFunc, body string) (int, configSourceStatus) {
	l.t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/", strings.NewReader(body))
	c.Set("role", "admin")
	c.Params = gin.Params{{Key: "projectId", Value: l.project}, {Key: "sourceId", Value: l.id}}
	fn(c)
	var s configSourceStatus
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if s.ID != "" {
		l.id = s.ID
	}
	if s.Error == "" && w.Code >= 400 {
		s.Error = w.Body.String()
	}
	return w.Code, s
}

func (l *configLab) spec(app string) string {
	l.t.Helper()
	o, err := l.h.K8s.GetResource(context.Background(), k8s.VestaAppGVR, vestaSystemNS, app)
	if err != nil {
		return "missing"
	}
	raw, _ := json.Marshal(o.Object["spec"])
	return strings.ReplaceAll(string(raw), `"project":"`+l.project+`",`, "")
}

func (l *configLab) set(app string, fn func(spec map[string]interface{})) {
	l.t.Helper()
	ctx := context.Background()
	o, err := l.h.K8s.GetResource(ctx, k8s.VestaAppGVR, vestaSystemNS, app)
	if err != nil {
		l.t.Fatal(err)
	}
	fn(o.Object["spec"].(map[string]interface{}))
	if _, err := l.h.K8s.UpdateResource(ctx, k8s.VestaAppGVR, vestaSystemNS, o); err != nil {
		l.t.Fatal(err)
	}
}

// poll is what the watch loop and a push do.
func (l *configLab) poll() {
	l.t.Helper()
	src, err := l.h.DB.GetConfigSource(context.Background(), l.project, l.id)
	if err != nil {
		l.t.Fatal(err)
	}
	l.h.syncUnattended(context.Background(), src)
}

func (l *configLab) want(what, got string, parts ...string) {
	l.t.Helper()
	for _, p := range parts {
		if no, is := strings.CutPrefix(p, "!"); strings.Contains(got, strings.TrimPrefix(p, "!")) == is {
			l.t.Errorf("%s: %q in %s: want %v", what, no, got, !is)
		}
	}
}

func actions(s configSourceStatus) string {
	var out []string
	for _, a := range s.Apps {
		out = append(out, a.Name+"="+a.Action)
	}
	return s.Status + " " + strings.Join(out, " ")
}

func TestConfigSync(t *testing.T) {
	l := newConfigLab(t)
	h := l.h
	l.repo.commit("web: {environments: [{name: prod, replicas: 3}]}", "api: {image: {repository: api}}")

	// Added without automatic sync: shown, not applied.
	if code, s := l.call(h.CreateConfigSource, `{"repository":"https://github.com/Acme/Config.git","path":"/deploy/"}`); code != 201 || actions(s) != "outOfSync api=create web=update" || s.Path != "deploy" || s.Repository != "acme/config" {
		t.Fatalf("%d %s %+v", code, actions(s), s)
	} else if ch := s.Apps[1].Changes; len(ch) != 1 || ch[0].Path != "environments[prod].replicas" || !s.Apps[1].Pending {
		t.Errorf("changes %+v", s.Apps[1])
	}
	if code, _ := l.call(h.CreateConfigSource, `{"repository":"acme/config","path":"deploy"}`); code != 409 {
		t.Errorf("the same source twice: %d", code)
	}
	l.want("before a sync", l.spec("web"), `"replicas":1`)
	l.poll()
	l.want("a check without automatic sync", l.spec("web"), `"replicas":1`)

	// Synced by hand. The deployed tag and what git does not mention stay.
	if _, s := l.call(h.SyncConfigSource, ``); actions(s) != "synced api= web=" || s.SyncedSHA != l.repo.sha {
		t.Fatalf("%s %+v", actions(s), s)
	}
	l.want("web", l.spec("web"), `"replicas":3`, `"tag":"v1"`, `"sleep"`, `"repository":"web"`)
	l.want("api waits to be started", l.spec("api"), `"desiredState":"stopped"`, `"port":3000`)
	if o, _ := h.K8s.GetResource(context.Background(), k8s.VestaAppGVR, vestaSystemNS, "api"); o.GetAnnotations()[awaitingFirstStartAnnotation] != "true" || o.GetLabels()["kubernetes.getvesta.sh/project"] != l.project {
		t.Errorf("api %v %v", o.GetAnnotations(), o.GetLabels())
	}

	// From here on it syncs by itself. A deploy is no difference; a change in Vesta is one,
	// but nobody undoes it.
	if _, s := l.call(h.UpdateConfigSource, `{"autoSync":true}`); !s.AutoSync || s.Prune {
		t.Fatalf("%+v", s)
	}
	l.set("web", func(s map[string]interface{}) {
		env := s["environments"].([]interface{})[0].(map[string]interface{})
		env["image"] = obj{"tag": "v2"}
	})
	reads := l.repo.reads
	l.poll()
	if _, s := l.call(h.CheckConfigSource, ``); actions(s) != "synced api= web=" {
		t.Errorf("after a deploy: %s", actions(s))
	}
	if l.repo.reads != reads {
		t.Error("files were read again for a commit already read")
	}
	l.set("web", func(s map[string]interface{}) {
		s["environments"].([]interface{})[0].(map[string]interface{})["replicas"] = int64(9)
	})
	l.poll()
	l.repo.commit("web: {environments: [{name: prod, replicas: 3}]}", "api: {image: {repository: api2}}")
	l.poll()
	l.want("a commit about another app", l.spec("web"), `"replicas":9`)
	l.want("the app the commit is about", l.spec("api"), `"repository":"api2"`)
	if _, s := l.call(h.CheckConfigSource, ``); actions(s) != "outOfSync api= web=update" || s.Apps[1].Pending {
		t.Errorf("a change made in Vesta: %s", actions(s))
	}

	// One bad app stops them all.
	l.repo.commit("web: {environments: [{name: prod, replicas: 4}]}", "api: {environments: [{name: dev, replicsa: 1}]}")
	l.poll()
	if _, s := l.call(h.SyncConfigSource, ``); s.Status != "error" {
		t.Errorf("a misspelt field: %s", actions(s))
	} else {
		l.want("the error", s.Error, "nothing was changed", "api:", "replicsa")
	}
	l.want("nothing applied", l.spec("web"), `"replicas":9`, `"tag":"v2"`)
	for commit, want := range map[string]string{
		"api: {environments: [{name: qa}]}":     "no environment named qa",
		"taken: {image: {repository: x}}":       "outside this project",
		"api: {service: {ports: [{port: 0}]}}":  "port",
		"api: {project: elsewhere, runtime: 1}": "synced into",
	} {
		l.repo.commit(commit)
		if _, s := l.call(h.SyncConfigSource, ``); s.Status != "error" || !strings.Contains(s.Error, want) {
			t.Errorf("%s: %s %q", commit, s.Status, s.Error)
		}
	}
	// A middleware limited to another project, on an app that exists and on a new one. One
	// limited to this project, or already attached before it was limited, is fine.
	for name, project := range map[string]string{"theirs": "other", "ours": l.project} {
		if _, err := h.K8s.CreateResource(context.Background(), k8s.VestaMiddlewareGVR, vestaSystemNS,
			clusterObj(vestaV1, "VestaMiddleware", vestaSystemNS, name, obj{"spec": obj{"project": project}}).Object); err != nil {
			t.Fatal(err)
		}
	}
	for _, commit := range []string{"api: {ingress: {middlewares: [theirs]}}", "new: {environments: [{name: dev, ingress: {middlewares: [theirs]}}]}"} {
		l.repo.commit(commit)
		if _, s := l.call(h.SyncConfigSource, ``); s.Status != "error" || !strings.Contains(s.Error, `"theirs" cannot be used here`) {
			t.Errorf("%s: %s %q", commit, s.Status, s.Error)
		}
	}
	l.want("an app with another project's middleware", l.spec("api")+l.spec("new"), "!theirs", "missing")
	l.set("api", func(s map[string]interface{}) { s["ingress"] = obj{"middlewares": []interface{}{"theirs"}} })
	l.repo.commit("web: {environments: [{name: prod, replicas: 9}]}", "api: {image: {repository: api2}, ingress: {middlewares: [ours, theirs]}}")
	if _, s := l.call(h.SyncConfigSource, ``); s.Status != "synced" {
		t.Errorf("a middleware the app already had: %s %q", s.Status, s.Error)
	}
	l.want("the middlewares", l.spec("api"), "ours", "theirs")

	l.want("the other project's app", l.spec("taken"), `"project":"other"`, "!image")

	// Approved while looking at an older commit.
	l.repo.commit("web: {environments: [{name: prod, replicas: 5}]}", "api: {image: {repository: api2}}")
	if code, s := l.call(h.SyncConfigSource, `{"commit":"old"}`); code != 409 || !strings.Contains(s.Error, "git changed since") {
		t.Errorf("a sync of a commit nobody saw: %d %q", code, s.Error)
	}
	l.want("not applied", l.spec("web"), `"replicas":9`)
	if _, s := l.call(h.SyncConfigSource, `{"commit":"`+l.repo.sha+`"}`); s.Status != "synced" {
		t.Errorf("%s", actions(s))
	}

	// An emptied folder deletes nothing, even with pruning on.
	l.call(h.UpdateConfigSource, `{"prune":true}`)
	l.repo.commit()
	l.poll()
	if _, s := l.call(h.SyncConfigSource, ``); !strings.Contains(s.Error, "no VestaApp was found in deploy") {
		t.Errorf("an empty folder: %q", s.Error)
	}
	l.want("web", l.spec("web"), "replicas")

	// Removed from git, with pruning.
	l.repo.commit("web: {image: {repository: web}}")
	l.poll()
	if got := l.spec("api"); got != "missing" {
		t.Errorf("api was not deleted: %s", got)
	}
	l.want("a setting removed from git", l.spec("web"), "!replicas", `"tag":"v2"`)

	// Another source may not take over an app.
	first := l.id
	if _, s := l.call(h.CreateConfigSource, `{"repository":"acme/second","autoSync":true}`); !strings.Contains(s.Error, "already synced from acme/config/deploy (main)") {
		t.Errorf("a second source: %q", s.Error)
	}
	second := l.id

	// Without pruning an app is let go, and no longer a difference.
	l.id = first
	l.call(h.UpdateConfigSource, `{"prune":false}`)
	l.repo.commit("extra: {desiredState: running, runtime: {port: 1}}")
	if _, s := l.call(h.CheckConfigSource, ``); actions(s) != "outOfSync extra=create web=release" {
		t.Errorf("%s", actions(s))
	}
	l.poll()
	if _, s := l.call(h.CheckConfigSource, ``); actions(s) != "synced extra=" {
		t.Errorf("%s", actions(s))
	}
	l.want("web", l.spec("web"), "tag")
	if o, _ := h.K8s.GetResource(context.Background(), k8s.VestaAppGVR, vestaSystemNS, "extra"); len(o.GetAnnotations()) != 0 {
		t.Error("an app git wants running is held back")
	}

	// Two syncs at once.
	src, _ := h.DB.GetConfigSource(context.Background(), l.project, l.id)
	_, release, _ := h.DB.TryAdvisoryLock(context.Background(), src.LockKey())
	if code, _ := l.call(h.SyncConfigSource, ``); code != http.StatusConflict {
		t.Errorf("a sync during a sync: %d", code)
	}
	release()

	if n := h.syncPushedConfig(context.Background(), &git.PushEvent{Repo: git.RepoRef{Provider: "github", Host: "github.com", Path: "acme/config"}, Branch: "other"}); n != 0 {
		t.Error("a push to another branch")
	}
	if code, _ := l.call(h.DeleteConfigSource, ``); code != 200 && code != 204 {
		t.Errorf("delete: %d", code)
	}
	l.want("its apps stay", l.spec("extra"), "runtime")
	if err := h.DB.DeleteProjectConfigSources(context.Background(), l.project); err != nil {
		t.Fatal(err)
	}
	l.id = second
	if code, _ := l.call(h.SyncConfigSource, ``); code != 404 {
		t.Errorf("a deleted source: %d", code)
	}
	if code, s := l.call(h.CreateConfigSource, `{"repository":"acme/config","branch":"nope"}`); code != 400 || !strings.Contains(s.Error, "not found") {
		t.Errorf("a missing branch: %d %s", code, s.Error)
	}
}

func TestExportConfig(t *testing.T) {
	h := backupHandler(nil, labelled(clusterObj(vestaV1, "VestaApp", vestaSystemNS, "web", obj{"spec": obj{"project": "shop", "image": obj{"repository": "r", "tag": "v1"}}}), "kubernetes.getvesta.sh/project", "shop"))
	for query, want := range map[string]int{"": 200, "?app=web": 200, "?app=nope": 404} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/"+query, nil)
		c.Params = gin.Params{{Key: "projectId", Value: "shop"}}
		h.ExportConfig(c)
		if w.Code != want || (want == 200 && (!strings.Contains(w.Body.String(), "name: web") || strings.Contains(w.Body.String(), "v1\n  "))) {
			t.Errorf("%q: %d\n%s", query, w.Code, w.Body)
		}
	}
}
