package services

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/git"
)

// memStore stands in for the builds table, which outlives the API process.
type memStore struct {
	mu         sync.Mutex
	builds     []*db.Build
	superseded bool
}

func (m *memStore) InsertBuild(_ context.Context, b db.Build) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b.ID, b.CreatedAt = fmt.Sprintf("b%d", len(m.builds)+1), time.Now()
	m.builds = append(m.builds, &b)
	return b.ID, nil
}

func (m *memStore) GetBuild(_ context.Context, id string) (*db.Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.builds {
		if b.ID == id {
			found := *b
			return &found, nil
		}
	}
	return nil, sql.ErrNoRows
}

func (m *memStore) UpdateBuildStatus(_ context.Context, id, status, msg string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.builds {
		if b.ID == id && (b.Status == "pending" || b.Status == "running") {
			b.Status, b.ErrorMessage = status, msg
			return true, nil
		}
	}
	return false, nil
}

func (m *memStore) OpenBuilds(context.Context) (open []db.Build, _ error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.builds {
		if b.Status == "pending" || b.Status == "running" {
			open = append(open, *b)
		}
	}
	return open, nil
}

func (m *memStore) BuildSuperseded(context.Context, db.Build, time.Time) (bool, error) {
	return m.superseded, nil
}

func (m *memStore) status(id string) string {
	b, _ := m.GetBuild(context.Background(), id)
	return b.Status
}

// cluster serves just enough of the Kubernetes API for a build: its Job, its git token and
// the app it deploys to.
type cluster struct {
	mu      sync.Mutex
	jobs    map[string]*batchv1.Job
	tags    []string // image patches, in order
	deleted []string // secrets
}

func (c *cluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	body, _ := io.ReadAll(r.Body)
	switch {
	case strings.Contains(r.URL.Path, "/jobs"):
		job := c.jobs[name]
		if r.Method == http.MethodPost {
			job = &batchv1.Job{}
			if err := json.Unmarshal(body, job); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			c.jobs[job.Name] = job
		}
		if job == nil {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`)
			return
		}
		_ = json.NewEncoder(w).Encode(job)
	case strings.Contains(r.URL.Path, "/vestaapps/"):
		if r.Method == http.MethodPatch && strings.Contains(string(body), "/image") {
			c.tags = append(c.tags, name+" "+string(body))
		}
		io.WriteString(w, `{"spec":{"environments":[{"name":"dev"}]}}`)
	default:
		if r.Method == http.MethodDelete {
			c.deleted = append(c.deleted, name)
		}
		io.WriteString(w, `{"kind":"Secret","apiVersion":"v1"}`)
	}
}

func (c *cluster) finish(job string, how batchv1.JobConditionType) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.jobs[job] == nil {
		c.jobs[job] = &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: job}}
	}
	c.jobs[job].Status.Conditions = []batchv1.JobCondition{{Type: how, Status: corev1.ConditionTrue, LastTransitionTime: metav1.Now()}}
}

func (c *cluster) deployed() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.tags...)
}

// statusProvider records what is reported to the git host.
type statusProvider struct {
	git.Provider
	mu      sync.Mutex
	reports []string
}

func (p *statusProvider) Kind() string { return git.ProviderGitLab }
func (p *statusProvider) CredentialFor(_ context.Context, conn git.Connection, _ git.RepoRef) (git.Credential, error) {
	if conn.SecretName == "" {
		return git.Credential{}, fmt.Errorf("connection has no credential")
	}
	return git.Credential{Username: "oauth2", Token: "token-of-" + conn.SecretName}, nil
}
func (p *statusProvider) ReportStatus(_ context.Context, conn git.Connection, ref git.RepoRef, sha string, state git.BuildState, _, _ string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reports = append(p.reports, fmt.Sprintf("%s %s/%s %s via %s", state, ref.Host, ref.Path, sha, conn.ID))
	return nil
}

type buildLab struct {
	store    *memStore
	cluster  *cluster
	provider *statusProvider
	url      string
}

func newBuildLab(t *testing.T) *buildLab {
	l := &buildLab{store: &memStore{}, cluster: &cluster{jobs: map[string]*batchv1.Job{}}, provider: &statusProvider{}}
	srv := httptest.NewServer(l.cluster)
	t.Cleanup(srv.Close)
	l.url = srv.URL
	return l
}

// api starts an API process. Calling it again is a restart: only the database and the
// cluster carry over.
func (l *buildLab) api(t *testing.T, pollEvery time.Duration) *Builder {
	t.Helper()
	clientset, err := kubernetes.NewForConfig(&rest.Config{Host: l.url, QPS: 1000, Burst: 1000,
		ContentConfig: rest.ContentConfig{ContentType: "application/json", AcceptContentTypes: "application/json"}})
	if err != nil {
		t.Fatal(err)
	}
	unreachable, _ := sql.Open("postgres", "postgres://x@127.0.0.1:1/x?sslmode=disable&connect_timeout=1")
	b := NewBuilder(clientset, nil, NewNotifier(&db.DB{DB: unreachable}))
	b.db, b.pollEvery = l.store, pollEvery
	b.SetProviders(git.NewRegistry(l.provider))
	b.SetConnectionResolver(func(_ context.Context, ref git.RepoRef, id string) (git.Connection, error) {
		if id == "elsewhere" {
			return git.Connection{ID: id, Provider: ref.Provider, Host: "git.other.example", SecretName: "other"}, nil
		}
		return git.Connection{ID: "conn-" + id, Provider: ref.Provider, Host: ref.Host, SecretName: "gitlab-main"}, nil
	})
	return b
}

const never = time.Hour // a poll interval that stands for a process that died

func gitlabBuild(sha string) BuildRequest {
	return BuildRequest{
		AppID: "web", ProjectID: "shop", Environment: "dev", Provider: git.ProviderGitLab, Host: "git.acme.example",
		Repository: "acme/web", CommitSHA: sha, ImageDest: "registry.acme.example:5000/acme/web:" + sha, ConnectionID: "7",
	}
}

func (l *buildLab) start(t *testing.T, b *Builder, req BuildRequest) (id, job string) {
	t.Helper()
	id, err := b.TriggerBuild(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	build, _ := l.store.GetBuild(context.Background(), id)
	return id, build.JobName
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never happened: %s", what)
}

func deployOf(tag string) string {
	return fmt.Sprintf(`web [{"op":"add","path":"/spec/environments/0/image","value":{"tag":%q}}]`, tag)
}

func TestBuildDeploysWithoutARestart(t *testing.T) {
	l := newBuildLab(t)
	id, job := l.start(t, l.api(t, 5*time.Millisecond), gitlabBuild("aaa111"))
	l.cluster.finish(job, batchv1.JobComplete)
	eventually(t, "success", func() bool { return l.store.status(id) == "success" })
	// The registry has a port, which is not the start of the tag.
	if got, want := l.cluster.deployed(), []string{deployOf("aaa111")}; !reflect.DeepEqual(got, want) {
		t.Errorf("deployed %q, want %q", got, want)
	}
}

func TestBuildThatFinishedWhileTheAPIWasDownIsDeployed(t *testing.T) {
	l := newBuildLab(t)
	id, job := l.start(t, l.api(t, never), gitlabBuild("aaa111"))
	l.cluster.finish(job, batchv1.JobComplete)

	l.api(t, never).ResumeBuilds(context.Background())

	if got := l.store.status(id); got != "success" {
		t.Errorf("status %q", got)
	}
	if got, want := l.cluster.deployed(), []string{deployOf("aaa111")}; !reflect.DeepEqual(got, want) {
		t.Errorf("deployed %q, want %q", got, want)
	}
	// Reported to the server and connection the build came from, which only the Job knows.
	if got, want := l.provider.reports, []string{"success git.acme.example/acme/web aaa111 via conn-7"}; !reflect.DeepEqual(got, want) {
		t.Errorf("reported %q, want %q", got, want)
	}
	if got := l.cluster.deleted; !reflect.DeepEqual(got, []string{"git-token-" + job}) {
		t.Errorf("deleted secrets %q", got)
	}
}

func TestBuildStillRunningAfterARestartIsFollowedToItsEnd(t *testing.T) {
	l := newBuildLab(t)
	id, job := l.start(t, l.api(t, never), gitlabBuild("aaa111"))
	l.api(t, 5*time.Millisecond).ResumeBuilds(context.Background())
	if got := l.store.status(id); got != "running" {
		t.Fatalf("status %q before the job ended", got)
	}
	l.cluster.finish(job, batchv1.JobFailed)
	eventually(t, "failure", func() bool { return l.store.status(id) == "failed" })
	if got := l.cluster.deployed(); got != nil {
		t.Errorf("a failed build deployed %q", got)
	}
}

func TestResumedBuildDoesNotReplaceANewerDeploy(t *testing.T) {
	l := newBuildLab(t)
	id, job := l.start(t, l.api(t, never), gitlabBuild("aaa111"))
	l.cluster.finish(job, batchv1.JobComplete)
	l.store.superseded = true
	l.api(t, never).ResumeBuilds(context.Background())
	if got := l.store.status(id); got != "success" {
		t.Errorf("status %q", got)
	}
	if got := l.cluster.deployed(); got != nil {
		t.Errorf("rolled out %q over something newer", got)
	}
}

func TestNewestOfSeveralFinishedBuildsIsDeployedLast(t *testing.T) {
	l := newBuildLab(t)
	b := l.api(t, never)
	for _, sha := range []string{"aaa111", "bbb222"} {
		_, job := l.start(t, b, gitlabBuild(sha))
		l.cluster.finish(job, batchv1.JobComplete)
	}
	l.api(t, never).ResumeBuilds(context.Background())
	if got, want := l.cluster.deployed(), []string{deployOf("aaa111"), deployOf("bbb222")}; !reflect.DeepEqual(got, want) {
		t.Errorf("deployed %q, want %q", got, want)
	}
}

// Installations hold rows left unfinished by restarts long ago.
func TestLongLostBuildsAreClosedQuietly(t *testing.T) {
	l := newBuildLab(t)
	old := time.Now().Add(-90 * 24 * time.Hour)
	l.store.builds = []*db.Build{
		{ID: "gone", AppID: "web", Environment: "dev", Status: "pending", JobName: "build-web-old", CommitSHA: "aaa111", Repository: "acme/web", CreatedAt: old},
		{ID: "nameless", AppID: "web", Environment: "dev", Status: "pending", CreatedAt: old},
	}
	l.api(t, never).ResumeBuilds(context.Background())
	for _, id := range []string{"gone", "nameless"} {
		if got := l.store.status(id); got != "failed" {
			t.Errorf("%s: status %q", id, got)
		}
	}
	if l.cluster.deployed() != nil || l.provider.reports != nil {
		t.Errorf("deployed %q, reported %q", l.cluster.deployed(), l.provider.reports)
	}
}

func TestOverlappingProcessesAnnounceABuildOnce(t *testing.T) {
	l := newBuildLab(t)
	id, job := l.start(t, l.api(t, 5*time.Millisecond), gitlabBuild("aaa111"))
	l.api(t, 5*time.Millisecond).ResumeBuilds(context.Background())
	l.cluster.finish(job, batchv1.JobComplete)
	eventually(t, "success", func() bool { return l.store.status(id) == "success" })
	time.Sleep(100 * time.Millisecond)
	l.provider.mu.Lock()
	defer l.provider.mu.Unlock()
	if len(l.provider.reports) != 1 {
		t.Errorf("reported %q", l.provider.reports)
	}
}

func TestCloneUsesTheConnectionsToken(t *testing.T) {
	l := newBuildLab(t)
	b := l.api(t, never)
	cred, err := b.cloneCredential(context.Background(), gitlabBuild("aaa111"))
	if err != nil || cred.Token != "token-of-gitlab-main" {
		t.Errorf("credential %+v, err %v", cred, err)
	}

	// An app must not get another server's token sent to the host it names.
	req := gitlabBuild("aaa111")
	req.ConnectionID = "elsewhere"
	if cred, err := b.cloneCredential(context.Background(), req); err == nil || !cred.Empty() {
		t.Errorf("handed out %+v for a different server", cred)
	}
}

func TestImageTag(t *testing.T) {
	for ref, want := range map[string]string{
		"ghcr.io/acme/web:abc": "abc", "registry:5000/web:abc": "abc", "registry:5000/acme/web:abc": "abc",
		"registry:5000/web": "", "web:abc": "abc", "web": "",
	} {
		if got := imageTag(ref); got != want {
			t.Errorf("imageTag(%q) = %q, want %q", ref, got, want)
		}
	}
}
