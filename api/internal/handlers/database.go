package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/models"
)

// Which database Vesta itself uses. That cannot be a setting in the database, so it is a
// Secret the API Deployment reads in preference to the one the chart configures.

const (
	databaseSecretKey   = "DATABASE_URL"
	restartedAnnotation = "kubectl.kubernetes.io/restartedAt"
	databaseCopyLimit   = 10 * time.Minute
)

// Variables so that tests need not wait.
var (
	// databaseSettle outlasts the cache in RefuseWhileMovingDatabase and whatever requests
	// were already being answered.
	databaseSettle       = 5 * time.Second
	databaseStartTimeout = 3 * time.Minute
	databasePoll         = 2 * time.Second
	moveCacheFor         = time.Second
)

// DatabaseURL is the database to use: the one set in the UI, or else the installed one.
func DatabaseURL() string {
	if v := os.Getenv("VESTA_DATABASE_URL_FROM_UI"); v != "" {
		return v
	}
	return os.Getenv("DATABASE_URL")
}

// databaseSecretName is empty when the chart is too old to read the Secret.
func databaseSecretName() string { return os.Getenv("VESTA_DATABASE_SECRET") }

// GetDatabase describes the database in use, without its password.
func (h *Handler) GetDatabase(c *gin.Context) {
	ctx := c.Request.Context()
	_, info, _ := db.ParseURL(DatabaseURL())
	source := "chart"
	switch {
	case os.Getenv("VESTA_DATABASE_URL_FROM_UI") != "":
		source = "ui"
	case databaseSecretName() != "" && info.Host == strings.TrimSuffix(databaseSecretName(), "-database")+"-postgres":
		source = "bundled"
	}
	var version string
	if err := h.DB.QueryRowContext(ctx, `SELECT current_setting('server_version')`).Scan(&version); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	move, err := h.DB.GetMove(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"connection": info, "source": source, "version": version, "move": move, "moving": move.Running(),
		"canChange": databaseSecretName() != "",
	})
}

// targetDatabase reads and checks the database a request names. It has answered when ok is
// false.
func (h *Handler) targetDatabase(c *gin.Context, raw string) (address string, info db.ConnInfo, found db.Inspection, ok bool) {
	refuse := func(err error) {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
	}
	address, info, err := db.ParseURL(raw)
	if err != nil {
		refuse(err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	if found, err = h.DB.Inspect(ctx, address, c.GetString("userId")); err != nil {
		refuse(err)
		return
	}
	return address, info, found, true
}

// CheckDatabase reports what is in another database, changing nothing.
func (h *Handler) CheckDatabase(c *gin.Context) {
	var req struct {
		URL string `json:"url" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "url is required"})
		return
	}
	if _, info, found, ok := h.targetDatabase(c, req.URL); ok {
		c.JSON(http.StatusOK, gin.H{"connection": info, "found": found})
	}
}

// MoveDatabase switches to another database: an empty one after copying everything into it,
// or one that already holds Vesta's data as it is.
func (h *Handler) MoveDatabase(c *gin.Context) {
	var req struct {
		URL string `json:"url" binding:"required"`
		// UseExisting confirms that nothing is copied.
		UseExisting bool `json:"useExisting"`
	}
	refuse := func(code int, message string) {
		c.JSON(code, models.ErrorResponse{Code: code, Message: message})
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		refuse(http.StatusBadRequest, "url is required")
		return
	}
	if databaseSecretName() == "" {
		refuse(http.StatusConflict, "upgrade the Vesta Helm chart first: the installed one cannot be pointed at another database from here")
		return
	}
	ctx := c.Request.Context()
	if _, err := h.DB.RunningUpdate(ctx); !errors.Is(err, db.ErrNotFound) {
		if err != nil {
			refuse(http.StatusInternalServerError, err.Error())
			return
		}
		refuse(http.StatusConflict, "an upgrade or installation is still running; wait for it to finish")
		return
	}
	address, info, found, ok := h.targetDatabase(c, req.URL)
	if !ok {
		return
	}
	switch {
	case found.State == db.TargetSame:
		refuse(http.StatusConflict, "Vesta already uses that database")
		return
	case found.State == db.TargetVesta && !req.UseExisting:
		refuse(http.StatusConflict, "that database already holds Vesta data, so nothing can be copied into it")
		return
	case found.State == db.TargetEmpty && req.UseExisting:
		refuse(http.StatusConflict, "that database holds no Vesta data to use")
		return
	case found.State == db.TargetVesta && !found.Admin:
		refuse(http.StatusConflict, "you are not an admin in that database, so switching to it would lock you out")
		return
	}
	if !h.requireReauth(c, c.GetString("userId")) {
		return
	}

	// Logged first, so that the entry is among what is copied.
	h.auditLog(c, "change_database", "settings", "database", info.Host+"/"+info.Database, "", "",
		map[string]interface{}{"copied": !req.UseExisting})
	move := db.Move{State: db.MoveCopying, Host: info.Host, Frozen: true, Until: time.Now().Add(databaseCopyLimit)}
	started, err := h.DB.StartMove(ctx, move)
	if err != nil {
		refuse(http.StatusInternalServerError, err.Error())
		return
	}
	if !started {
		refuse(http.StatusConflict, "Vesta is already moving to another database")
		return
	}
	go h.moveDatabase(address, move, !req.UseExisting)
	c.JSON(http.StatusAccepted, gin.H{"move": move})
}

// moveDatabase does the move. Until the new process is up, any failure leaves Vesta where
// it was.
func (h *Handler) moveDatabase(address string, move db.Move, copyData bool) {
	err := h.tryMoveDatabase(address, move, copyData)
	if err == nil {
		log.Printf("[database] now using %s", move.Host)
		return
	}
	log.Printf("[database] move to %s failed: %v", move.Host, err)
	failed := db.Move{State: db.MoveFailed, Host: move.Host, Message: err.Error()}
	if err := h.DB.SetMove(context.Background(), failed); err != nil {
		log.Printf("[database] could not record that: %v", err)
	}
}

func (h *Handler) tryMoveDatabase(address string, move db.Move, copyData bool) error {
	ctx, cancel := context.WithDeadline(context.Background(), move.Until)
	defer cancel()
	time.Sleep(databaseSettle)

	target, err := db.New(address)
	if err != nil {
		return err
	}
	defer target.Close()
	if copyData {
		rows, err := h.DB.CopyTo(ctx, target)
		if err != nil {
			return err
		}
		log.Printf("[database] copied %d rows to %s", rows, move.Host)
	}

	// The new process turns this into "done", which is how this one learns that it works.
	move.State, move.Until = db.MoveRestarting, time.Now().Add(databaseStartTimeout+time.Minute)
	arriving := move
	arriving.Frozen = false
	if err := target.SetMove(ctx, arriving); err != nil {
		return err
	}
	if err := h.DB.SetMove(ctx, move); err != nil {
		return err
	}
	goBack := func(reason error, undo func(context.Context) error) error {
		if err := undo(context.Background()); err != nil {
			return fmt.Errorf("%w, and going back failed: %v", reason, err)
		}
		// The copy ages from here on. Left in place, it would pass for current data, and
		// keep a second attempt from copying.
		if copyData {
			if err := target.Clear(context.Background()); err != nil {
				log.Printf("[database] could not empty the new database again: %v", err)
			}
		}
		return reason
	}
	undo, err := h.pointAtDatabase(ctx, address)
	if err != nil {
		return goBack(err, undo)
	}

	for deadline := time.Now().Add(databaseStartTimeout); time.Now().Before(deadline); time.Sleep(databasePoll) {
		if m, err := target.GetMove(ctx); err == nil && m != nil && m.State == db.MoveDone {
			// This process is about to be replaced. Whatever it is still asked to change
			// would be lost, so it keeps refusing.
			move.Until = time.Now().Add(databaseCopyLimit)
			return h.DB.SetMove(context.Background(), move)
		}
	}
	return goBack(fmt.Errorf("Vesta did not start on the new database within %s, so it stays on the one it had", databaseStartTimeout), undo)
}

// pointAtDatabase stores the address and restarts the API. Kubernetes keeps the running
// process until the new one is ready. undo puts both back, and is to be called on an error too.
func (h *Handler) pointAtDatabase(ctx context.Context, address string) (undo func(context.Context) error, err error) {
	undo = func(context.Context) error { return nil }
	ns, name := ReleaseNamespace(), databaseSecretName()
	secrets, deployments := h.K8s.Clientset.CoreV1().Secrets(ns), h.K8s.Clientset.AppsV1().Deployments(ns)
	deployment := os.Getenv("VESTA_API_DEPLOYMENT")

	current, err := deployments.Get(ctx, deployment, metav1.GetOptions{})
	if err != nil {
		return undo, err
	}
	before, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return undo, err
	}
	existed := err == nil

	store := func(ctx context.Context, value []byte) error {
		_, err := secrets.Update(ctx, databaseSecret(ns, name, value), metav1.UpdateOptions{})
		if apierrors.IsNotFound(err) {
			_, err = secrets.Create(ctx, databaseSecret(ns, name, value), metav1.CreateOptions{})
		}
		return err
	}
	restart := func(ctx context.Context, at interface{}) error {
		patch, err := json.Marshal(map[string]interface{}{"spec": map[string]interface{}{"template": map[string]interface{}{
			"metadata": map[string]interface{}{"annotations": map[string]interface{}{restartedAnnotation: at}}}}})
		if err != nil {
			return err
		}
		_, err = deployments.Patch(ctx, deployment, types.StrategicMergePatchType, patch, metav1.PatchOptions{})
		return err
	}
	undo = func(ctx context.Context) error {
		var err error
		if existed {
			err = store(ctx, before.Data[databaseSecretKey])
		} else if err = secrets.Delete(ctx, name, metav1.DeleteOptions{}); apierrors.IsNotFound(err) {
			err = nil
		}
		if err != nil {
			return err
		}
		// The value it had: the Deployment is then as it was, and the running pods stay.
		var at interface{}
		if v, ok := current.Spec.Template.Annotations[restartedAnnotation]; ok {
			at = v
		}
		return restart(ctx, at)
	}

	if err := store(ctx, []byte(address)); err != nil {
		return undo, err
	}
	return undo, restart(ctx, time.Now().Format(time.RFC3339))
}

// databaseSecret is not labelled as other Secrets the API makes are: those go into backups,
// and restoring this one elsewhere would point two installations at one database.
func databaseSecret(ns, name string, value []byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{
			"app.kubernetes.io/part-of": "vesta", "app.kubernetes.io/component": "database-connection"}},
		Data: map[string][]byte{databaseSecretKey: value},
	}
}

// ConfirmDatabase records, once this process can serve, that the move it was started for
// worked.
func (h *Handler) ConfirmDatabase(ctx context.Context) {
	if os.Getenv("VESTA_DATABASE_URL_FROM_UI") == "" || h.databaseConfirmed.Load() {
		return
	}
	m, err := h.DB.GetMove(ctx)
	if err != nil {
		return
	}
	// Frozen means this process is the old one, moving on to yet another database.
	if m != nil && m.State == db.MoveRestarting {
		if m.Frozen {
			return
		}
		if err := h.DB.SetMove(ctx, db.Move{State: db.MoveDone, Host: m.Host}); err != nil {
			return
		}
	}
	h.databaseConfirmed.Store(true)
}

// RefuseWhileMovingDatabase turns changes away while Vesta's records are being copied, since
// they would be missing from the copy. Deploying an image stays possible: it changes the
// cluster, and only its line in the audit log can be lost.
func (h *Handler) RefuseWhileMovingDatabase() gin.HandlerFunc {
	var mu sync.Mutex
	var checked time.Time
	var frozen bool
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			return
		}
		if c.FullPath() == "/api/v1/apps/:appId/deploy" {
			return
		}
		mu.Lock()
		if time.Since(checked) >= moveCacheFor {
			if m, err := h.DB.GetMove(c.Request.Context()); err == nil {
				frozen = m.Running() && m.Frozen
				checked = time.Now()
			}
		}
		refuse := frozen
		mu.Unlock()
		if refuse {
			c.Header("Retry-After", "30")
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, models.ErrorResponse{Code: 503,
				Message: "Vesta is moving to another database and accepts no changes for a moment; try again in a minute"})
		}
	}
}
