package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/db"
)

func databaseName(t *testing.T, d *db.DB) string {
	t.Helper()
	var name string
	if err := d.QueryRow("SELECT current_database()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	return name
}

func testDatabaseURL(t *testing.T, name string) string {
	t.Helper()
	u, err := url.Parse(os.Getenv("VESTA_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func TestMoveDatabase(t *testing.T) {
	old, target := freshDB(t, "from"), freshDB(t, "to")
	ctx := context.Background()
	address := testDatabaseURL(t, databaseName(t, target))
	t.Setenv("DATABASE_URL", testDatabaseURL(t, databaseName(t, old)))
	t.Setenv("VESTA_DATABASE_SECRET", "vesta-database")
	t.Setenv("VESTA_API_DEPLOYMENT", "vesta-api")
	t.Setenv("VESTA_DATABASE_URL_FROM_UI", "")
	databaseSettle, databaseStartTimeout, databasePoll, moveCacheFor = 0, 400*time.Millisecond, 20*time.Millisecond, 0

	h := backupHandler(old)
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "vesta-api", Namespace: "vesta-system"}}
	h.K8s.Clientset = fake.NewSimpleClientset(deployment)
	var userID string
	if err := old.QueryRow(`INSERT INTO users (email, username, password_hash, role) VALUES ('a@x.test', 'a', 'h', 'admin') RETURNING id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}

	r := gin.New()
	r.Use(h.RefuseWhileMovingDatabase(), func(c *gin.Context) { c.Set("userId", userID) })
	r.GET("/database", h.GetDatabase)
	r.POST("/check", h.CheckDatabase)
	r.POST("/database", h.MoveDatabase)
	r.POST("/other", func(c *gin.Context) { c.Status(204) })
	r.POST("/api/v1/apps/:appId/deploy", func(c *gin.Context) { c.Status(204) })
	send := func(method, path string, body interface{}, grant string) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
		req.Header.Set(ReauthHeader, grant)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if strings.Contains(w.Body.String(), "postgres:x") || strings.Contains(w.Body.String(), "://") {
			t.Errorf("%s %s gives away the connection: %s", method, path, w.Body)
		}
		return w
	}
	grant := func() string {
		id, err := old.CreateReauthGrant(ctx, userID, "password", time.Now().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	move := func(body gin.H, grant string, want int) string {
		t.Helper()
		w := send("POST", "/database", body, grant)
		if w.Code != want {
			t.Fatalf("got %d, want %d: %s", w.Code, want, w.Body)
		}
		return w.Body.String()
	}
	settled := func() *db.Move {
		t.Helper()
		for i := 0; i < 200; i++ {
			if m, err := old.GetMove(ctx); err == nil && m != nil && m.State != db.MoveCopying && m.State != db.MoveRestarting {
				return m
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("the move never ended")
		return nil
	}
	stored := func() string {
		s, err := h.K8s.Clientset.CoreV1().Secrets("vesta-system").Get(ctx, "vesta-database", metav1.GetOptions{})
		if err != nil {
			return ""
		}
		return string(s.Data["DATABASE_URL"])
	}
	restarted := func() string {
		d, err := h.K8s.Clientset.AppsV1().Deployments("vesta-system").Get(ctx, "vesta-api", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return d.Spec.Template.Annotations[restartedAnnotation]
	}

	if w := send("POST", "/check", gin.H{"url": address}, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"empty"`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	move(gin.H{"url": address}, "", http.StatusForbidden)
	move(gin.H{"url": address, "useExisting": true}, grant(), http.StatusConflict)
	move(gin.H{"url": DatabaseURL()}, grant(), http.StatusConflict)
	if stored() != "" || restarted() != "" {
		t.Fatal("a refused move changed something")
	}

	// Nothing starts on the new database, so everything has to go back.
	move(gin.H{"url": address}, grant(), http.StatusAccepted)
	if w := send("POST", "/other", nil, ""); w.Code != http.StatusServiceUnavailable {
		t.Errorf("a change during the move: %d", w.Code)
	}
	if w := send("POST", "/api/v1/apps/web/deploy", nil, ""); w.Code != 204 {
		t.Errorf("a deploy during the move: %d", w.Code)
	}
	if m := settled(); m.State != db.MoveFailed || !strings.Contains(m.Message, "did not start") {
		t.Errorf("%+v", m)
	}
	if stored() != "" || restarted() != "" {
		t.Errorf("left behind: %q %q", stored(), restarted())
	}
	if w := send("POST", "/other", nil, ""); w.Code != 204 {
		t.Errorf("a change after the move: %d", w.Code)
	}

	// Again, with a new process that comes up.
	databaseStartTimeout = 10 * time.Second
	move(gin.H{"url": address}, grant(), http.StatusAccepted)
	for i := 0; stored() == "" || restarted() == ""; i++ {
		if i > 200 {
			t.Fatal("never restarted")
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Setenv("VESTA_DATABASE_URL_FROM_UI", stored())
	next := backupHandler(target)
	next.ConfirmDatabase(ctx)
	if m, err := target.GetMove(ctx); err != nil || m == nil || m.State != db.MoveDone {
		t.Fatalf("%+v %v", m, err)
	}
	for i := 0; ; i++ {
		m, err := old.GetMove(ctx)
		if err == nil && m.Running() && time.Until(m.Until) > 5*time.Minute {
			break
		}
		if i > 200 {
			t.Fatalf("the old process does not know: %+v %v", m, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if w := send("POST", "/other", nil, ""); w.Code != http.StatusServiceUnavailable {
		t.Errorf("the old process still takes changes: %d", w.Code)
	}
	if user, err := target.GetUserByID(ctx, userID); err != nil || user.Username != "a" {
		t.Errorf("%+v %v", user, err)
	}
	var logged int
	if err := target.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'change_database'`).Scan(&logged); err != nil || logged != 2 {
		t.Errorf("%d audit entries: %v", logged, err)
	}
	if w := send("GET", "/database", nil, ""); !strings.Contains(w.Body.String(), `"source":"ui"`) {
		t.Error(w.Body)
	}

	secret, _ := h.K8s.Clientset.CoreV1().Secrets("vesta-system").Get(ctx, "vesta-database", metav1.GetOptions{})
	raw, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(secret)
	o := clusterObj("v1", "Secret", "vesta-system", "vesta-database", raw)
	o.SetLabels(secret.Labels)
	if h.wantedSecret(o) {
		t.Error("the connection would go into backups")
	}
}
