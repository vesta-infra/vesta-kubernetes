package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/util/retry"

	"kubernetes.getvesta.sh/api/internal/configsync"
	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/git"
	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/rbac"
	"kubernetes.getvesta.sh/api/internal/services"
)

// Syncing apps from YAML in git.
//
// Git manages the fields it mentions and no others, so what a deploy or someone in the UI
// sets stays as it is. A sync nobody asked for only touches apps whose description in git
// changed since the last one: a setting changed in Vesta shows up as a difference, rather
// than being undone minutes later.

const (
	configSyncInterval = 3 * time.Minute
	configSyncTimeout  = 3 * time.Minute
	configSyncRetry    = 30 * time.Second
	configSyncUser     = "git sync"
)

// errConfigUnreadable is git not answering, as opposed to a mistake in what it holds.
type errConfigUnreadable struct{ error }

func (e errConfigUnreadable) Unwrap() error { return e.error }

var errConfigMoved = stderrors.New("git changed since you looked; review the new differences and sync again")

var errConfigSyncBusy = stderrors.New("this source is being synced right now; try again in a moment")

// configAppStatus is how one app compares with git.
type configAppStatus struct {
	Name string `json:"name"`
	File string `json:"file,omitempty"`
	// Action is what a sync would do: create, update, delete, release (leave the app, stop
	// managing it) or "" when it matches git.
	Action  string              `json:"action"`
	Changes []configsync.Change `json:"changes"`
	// Pending is set when git changed since this app was last synced. Without it, a
	// difference comes from a change made in Vesta.
	Pending bool `json:"pending"`
	// SetsImageTag warns that syncing replaces the tag a deploy wrote.
	SetsImageTag bool `json:"setsImageTag"`
}

type configSourceStatus struct {
	db.ConfigSource
	// Status is synced, outOfSync or error.
	Status string            `json:"status"`
	Apps   []configAppStatus `json:"apps"`
}

// compareConfig works out what syncing a source would do to the project's apps.
func compareConfig(src db.ConfigSource, desired, applied configsync.Apps, live map[string]map[string]interface{}) []configAppStatus {
	out := []configAppStatus{}
	for name, want := range desired {
		was, known := applied[name]
		s := configAppStatus{Name: name, File: want.File, Pending: !known || !configsync.Same(was, want),
			SetsImageTag: configsync.SetsImageTag(want.Spec), Changes: []configsync.Change{}}
		if spec, exists := live[name]; !exists {
			s.Action = "create"
		} else if s.Changes = configsync.Diff(spec, configsync.Merge(was.Spec, want.Spec, spec)); len(s.Changes) > 0 {
			s.Action = "update"
		}
		out = append(out, s)
	}
	for name, was := range applied {
		if _, still := desired[name]; still {
			continue
		}
		s := configAppStatus{Name: name, File: was.File, Action: "release", Pending: true, Changes: []configsync.Change{}}
		if _, exists := live[name]; exists && src.Prune {
			s.Action = "delete"
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// projectAppSpecs returns the settings of every app in a project, by name.
func (h *Handler) projectAppSpecs(ctx context.Context, project string) (map[string]map[string]interface{}, error) {
	list, err := h.K8s.ListResources(ctx, k8s.VestaAppGVR, vestaSystemNS, "kubernetes.getvesta.sh/project="+project)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]interface{}{}
	for _, item := range list.Items {
		spec, _, _ := unstructuredNestedMap(item.Object, "spec")
		if getNestedString(spec, "project") == project {
			out[item.GetName()] = spec
		}
	}
	return out, nil
}

func decodeConfig(src db.ConfigSource) (desired, applied configsync.Apps, err error) {
	desired, applied = configsync.Apps{}, configsync.Apps{}
	if err = desired.Decode(src.Desired); err == nil {
		err = applied.Decode(src.Applied)
	}
	return desired, applied, err
}

func (h *Handler) configStatus(src db.ConfigSource, live map[string]map[string]interface{}) (configSourceStatus, error) {
	desired, applied, err := decodeConfig(src)
	if err != nil {
		return configSourceStatus{}, err
	}
	s := configSourceStatus{ConfigSource: src, Status: "synced", Apps: compareConfig(src, desired, applied, live)}
	for _, a := range s.Apps {
		if a.Action != "" {
			s.Status = "outOfSync"
		}
	}
	if src.Error != "" {
		s.Status = "error"
	}
	return s, nil
}

// readConfig brings a source up to date with its branch. What it said before is kept when
// the new commit cannot be used.
func (h *Handler) readConfig(ctx context.Context, src *db.ConfigSource) error {
	impl, _ := h.GitProviders.Get(src.Provider)
	reader, ok := impl.(git.FileReader)
	if !ok {
		return fmt.Errorf("Vesta cannot read files from %s", src.Provider)
	}
	ref := git.RepoRef{Provider: src.Provider, Host: src.Host, Path: src.Repository}
	conn := h.connectionFor(ctx, ref, src.ConnectionID)
	sha, err := reader.Head(ctx, conn, ref, src.Branch)
	if err != nil {
		return errConfigUnreadable{err}
	}
	// After an error the files are read again, as it may be what went wrong.
	if sha == src.CommitSHA && src.Error == "" {
		return nil
	}
	files, err := reader.YAMLFiles(ctx, conn, ref, sha, src.Path)
	if err != nil {
		return errConfigUnreadable{err}
	}
	apps, err := configsync.Parse(files, src.ProjectID)
	if err != nil {
		return fmt.Errorf("commit %.8s: %w", sha, err)
	}
	// Never taken to mean that every app was removed: a renamed folder looks the same.
	if len(apps) == 0 {
		where := "the repository"
		if src.Path != "" {
			where = src.Path
		}
		return fmt.Errorf("no VestaApp was found in %s on branch %s", where, src.Branch)
	}
	desired, err := json.Marshal(apps)
	if err != nil {
		return err
	}
	// Together, so that the commit always says where the description came from.
	src.CommitSHA, src.Desired = sha, desired
	return nil
}

// syncConfig reads a source and, if apply says so, applies it: every app when someone asked,
// or with onlyChanged just those git changed. All of them are tried out on the cluster
// first, and nothing is applied unless all are accepted.
//
// With seen, nothing is applied if git is no longer at that commit: the person who approved
// the sync was shown something else.
//
// It returns the names of the apps it changed. Whatever goes wrong with the source itself is
// also recorded in it.
func (h *Handler) syncConfig(ctx context.Context, src *db.ConfigSource, apply, onlyChanged bool, seen string) ([]string, error) {
	locked, release, err := h.DB.TryAdvisoryLock(ctx, src.LockKey())
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, errConfigSyncBusy
	}
	defer release()
	// Another replica may have synced it since it was looked up.
	if *src, err = h.DB.GetConfigSource(ctx, src.ProjectID, src.ID); err != nil {
		return nil, err
	}

	var done []string
	err = h.readConfig(ctx, src)
	moved := err == nil && apply && seen != "" && seen != src.CommitSHA
	if err == nil && apply && !moved {
		done, err = h.applyConfig(ctx, src, onlyChanged)
	}
	now := time.Now()
	src.CheckedAt, src.Error = &now, ""
	if err != nil {
		src.Error = err.Error()
	}
	// What was applied has to be remembered even if the caller has gone.
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if serr := h.DB.SaveConfigSourceState(save, *src); serr != nil {
		return done, fmt.Errorf("could not record the sync: %w", serr)
	}
	if moved {
		return nil, errConfigMoved
	}
	return done, err
}

func (h *Handler) applyConfig(ctx context.Context, src *db.ConfigSource, onlyChanged bool) ([]string, error) {
	desired, applied, err := decodeConfig(*src)
	if err != nil {
		return nil, err
	}
	live, err := h.projectAppSpecs(ctx, src.ProjectID)
	if err != nil {
		return nil, err
	}
	var todo []configAppStatus
	for _, a := range compareConfig(*src, desired, applied, live) {
		if a.Pending || !onlyChanged {
			todo = append(todo, a)
		}
	}
	if len(todo) == 0 {
		src.SyncedSHA = src.CommitSHA
		return nil, nil
	}

	project, err := h.K8s.GetResource(ctx, k8s.VestaProjectGVR, vestaSystemNS, src.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("reading project %s: %w", src.ProjectID, err)
	}
	environments := map[string]bool{}
	envs, _, _ := unstructuredNestedSlice(project.Object, "spec", "environments")
	for _, e := range envs {
		if m, ok := e.(map[string]interface{}); ok {
			environments[getNestedString(m, "name")] = true
		}
	}
	owner, err := h.configOwners(ctx, *src)
	if err != nil {
		return nil, err
	}

	client := h.K8s.Bulk()
	write := func(a configAppStatus, dryRun bool) (string, error) {
		switch a.Action {
		case "delete":
			if dryRun {
				return a.Action, nil
			}
			err := client.DeleteResource(ctx, k8s.VestaAppGVR, vestaSystemNS, a.Name)
			if errors.IsNotFound(err) {
				return "", nil
			}
			return a.Action, err
		case "release":
			return "", nil
		}
		return h.applyConfigApp(ctx, client, src.ProjectID, a.Name, applied[a.Name].Spec, desired[a.Name].Spec, dryRun)
	}

	var problems []error
	for _, a := range todo {
		err := checkConfigApp(desired[a.Name].Spec, environments)
		if other := owner[a.Name]; other != "" && err == nil {
			err = fmt.Errorf("already synced from %s", other)
		}
		if err == nil {
			_, err = write(a, true)
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", a.Name, err))
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("nothing was changed:\n%w", stderrors.Join(problems...))
	}

	var done []string
	for _, a := range todo {
		if h.Scope != nil {
			h.Scope.Invalidate(a.Name)
		}
		did, err := write(a, false)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", a.Name, err))
			continue
		}
		if want, ok := desired[a.Name]; ok {
			applied[a.Name] = want
		} else {
			delete(applied, a.Name)
		}
		if did == "" {
			continue
		}
		done = append(done, a.Name)
		event := services.NotificationEvent{ProjectID: src.ProjectID, AppID: a.Name, TriggeredBy: configSyncUser}
		switch did {
		case "create":
			event.Type, event.Message = services.EventAppCreated, fmt.Sprintf("App %s created in project %s from git", a.Name, src.ProjectID)
		case "delete":
			event.Type, event.Message = services.EventAppDeleted, fmt.Sprintf("App %s deleted from project %s, because it was removed from git", a.Name, src.ProjectID)
		default:
			continue
		}
		h.Notifier.Send(ctx, event)
	}
	if src.Applied, err = json.Marshal(applied); err != nil {
		return done, err
	}
	if len(problems) > 0 {
		return done, stderrors.Join(problems...)
	}
	now := time.Now()
	src.SyncedAt, src.SyncedSHA = &now, src.CommitSHA
	return done, nil
}

// configOwners names, for each app, another source it is synced from.
func (h *Handler) configOwners(ctx context.Context, src db.ConfigSource) (map[string]string, error) {
	all, err := h.DB.ListConfigSources(ctx, src.ProjectID)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, other := range all {
		if other.ID == src.ID {
			continue
		}
		_, applied, err := decodeConfig(other)
		if err != nil {
			return nil, err
		}
		for name := range applied {
			out[name] = strings.TrimSuffix(other.Repository+"/"+other.Path, "/") + " (" + other.Branch + ")"
		}
	}
	return out, nil
}

func checkConfigApp(want map[string]interface{}, environments map[string]bool) error {
	envs, _ := want["environments"].([]interface{})
	for _, e := range envs {
		if m, ok := e.(map[string]interface{}); ok && !environments[getNestedString(m, "name")] {
			return fmt.Errorf("the project has no environment named %s", getNestedString(m, "name"))
		}
	}
	return nil
}

// applyConfigApp writes one app and says what it did. Strict validation is what catches a
// misspelt field, which the cluster would otherwise drop without a word.
func (h *Handler) applyConfigApp(ctx context.Context, client *k8s.Client, project, name string, base, want map[string]interface{}, dryRun bool) (string, error) {
	var dry []string
	if dryRun {
		dry = []string{metav1.DryRunAll}
	}
	apps := client.Dynamic.Resource(k8s.VestaAppGVR).Namespace(vestaSystemNS)
	did := ""
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		did = ""
		existing, err := apps.Get(ctx, name, metav1.GetOptions{})
		if err != nil && !errors.IsNotFound(err) {
			return err
		}
		if err == nil {
			live, _, _ := unstructuredNestedMap(existing.Object, "spec")
			if getNestedString(live, "project") != project || existing.GetLabels()["kubernetes.getvesta.sh/project"] != project {
				return fmt.Errorf("an app with this name exists outside this project; app names are shared by the whole installation")
			}
			spec := configsync.Merge(base, want, live)
			if reflect.DeepEqual(spec, live) {
				return nil
			}
			if err := checkConfigSpec(spec, live); err != nil {
				return err
			}
			if err := h.checkAttached(ctx, middlewaresOf(name, live), name, spec); err != nil {
				return err
			}
			existing.Object["spec"] = spec
			did = "update"
			_, err = apps.Update(ctx, existing, metav1.UpdateOptions{DryRun: dry, FieldValidation: metav1.FieldValidationStrict})
			return err
		}

		spec := configsync.Merge(nil, want, map[string]interface{}{"project": project})
		if _, ok := spec["runtime"]; !ok {
			spec["runtime"] = map[string]interface{}{"port": int64(3000)}
		}
		if err := checkConfigSpec(spec, nil); err != nil {
			return err
		}
		if err := h.checkAttached(ctx, nil, name, spec); err != nil {
			return err
		}
		app := map[string]interface{}{
			"apiVersion": configsync.APIVersion, "kind": "VestaApp",
			"metadata": map[string]interface{}{
				"name": name, "namespace": vestaSystemNS,
				"labels": map[string]interface{}{"kubernetes.getvesta.sh/project": project},
			},
			"spec": spec,
		}
		// Like any new app it waits to be started, unless git says what state it wants.
		if state := getNestedString(spec, "desiredState"); state == "" || state == "stopped" {
			createStopped(app)
		}
		did = "create"
		_, err = apps.Create(ctx, &unstructured.Unstructured{Object: app}, metav1.CreateOptions{DryRun: dry, FieldValidation: metav1.FieldValidationStrict})
		return err
	})
	if err != nil {
		return "", err
	}
	return did, nil
}

// checkConfigSpec applies the checks an app saved through the API gets.
func checkConfigSpec(spec, live map[string]interface{}) error {
	service, _ := spec["service"].(map[string]interface{})
	envs, _ := spec["environments"].([]interface{})
	if err := validateAppServiceConfig(service, envs); err != nil {
		return err
	}
	return validateIngressCertAnnotations(spec, live)
}

// WatchConfigSources checks every source for new commits, for repositories whose pushes do
// not reach Vesta, and to retry what failed.
func (h *Handler) WatchConfigSources(ctx context.Context) {
	ticker := time.NewTicker(configSyncInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		sources, err := h.DB.ListConfigSources(ctx, "")
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("[config-sync] listing sources: %v", err)
			}
			continue
		}
		for _, src := range sources {
			h.syncUnattended(ctx, src)
		}
	}
}

// syncPushedConfig starts a check of every source on the branch that was pushed to, and
// returns how many there are.
func (h *Handler) syncPushedConfig(ctx context.Context, ev *git.PushEvent) int {
	sources, err := h.DB.ListConfigSources(ctx, "")
	if err != nil {
		log.Printf("[config-sync] listing sources: %v", err)
		return 0
	}
	n := 0
	for _, src := range sources {
		ref := git.RepoRef{Provider: src.Provider, Host: src.Host, Path: src.Repository}
		if !ref.Equal(ev.Repo) || ev.Branch == "" || ev.Branch != src.Branch {
			continue
		}
		n++
		go h.syncUnattended(context.WithoutCancel(ctx), src)
	}
	return n
}

// syncUnattended checks a source, and applies it if it is set to sync by itself.
func (h *Handler) syncUnattended(ctx context.Context, src db.ConfigSource) {
	ctx, cancel := context.WithTimeout(ctx, configSyncTimeout)
	defer cancel()
	before := src.Error
	done, err := h.syncConfig(ctx, &src, src.AutoSync, true, "")
	// A git host that is briefly away is not worth a message.
	var unreadable errConfigUnreadable
	if before == "" && stderrors.As(err, &unreadable) {
		select {
		case <-time.After(configSyncRetry):
			done, err = h.syncConfig(ctx, &src, src.AutoSync, true, "")
		case <-ctx.Done():
		}
	}
	if stderrors.Is(err, errConfigSyncBusy) || stderrors.Is(err, sql.ErrNoRows) {
		return
	}
	if err != nil {
		log.Printf("[config-sync] %s in project %s: %v", src.Repository, src.ProjectID, err)
		// Said once, not on every retry.
		if src.Error != "" && src.Error != before {
			h.Notifier.Send(ctx, services.NotificationEvent{Type: services.EventConfigSyncFailed, ProjectID: src.ProjectID, TriggeredBy: configSyncUser,
				Message: fmt.Sprintf("App config from %s (%s) could not be synced: %s", src.Repository, src.Branch, src.Error)})
		}
	}
	if len(done) > 0 {
		entry := db.AuditLogEntry{Username: configSyncUser, Action: "sync_config", ResourceType: "config_source", ResourceID: src.ID,
			ResourceName: src.Repository, ProjectID: src.ProjectID, Metadata: map[string]interface{}{"commit": src.CommitSHA, "apps": done}}
		if err := h.DB.InsertAuditLog(context.WithoutCancel(ctx), entry); err != nil {
			log.Printf("[config-sync] audit: %v", err)
		}
	}
}

func (h *Handler) ListConfigSources(c *gin.Context) {
	ctx, project := c.Request.Context(), c.Param("projectId")
	sources, err := h.DB.ListConfigSources(ctx, project)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	items := []configSourceStatus{}
	if len(sources) > 0 {
		live, err := h.projectAppSpecs(ctx, project)
		if err != nil {
			c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
			return
		}
		for _, src := range sources {
			s, err := h.configStatus(src, live)
			if err != nil {
				c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
				return
			}
			items = append(items, s)
		}
	}
	c.JSON(http.StatusOK, models.ListResponse{Items: items, Total: len(items)})
}

func (h *Handler) CreateConfigSource(c *gin.Context) {
	ctx, project := c.Request.Context(), c.Param("projectId")
	var req struct {
		Repository   string `json:"repository" binding:"required"`
		Provider     string `json:"provider"`
		Host         string `json:"host"`
		ConnectionID string `json:"connectionId"`
		Branch       string `json:"branch"`
		Path         string `json:"path"`
		AutoSync     bool   `json:"autoSync"`
		Prune        bool   `json:"prune"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	if req.Provider == "" {
		req.Provider = git.ProviderGitHub
	}
	if req.Branch = strings.TrimSpace(req.Branch); req.Branch == "" {
		req.Branch = "main"
	}
	ref, err := git.ParseRepoRef(req.Provider, req.Host, req.Repository)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	if _, err := h.K8s.GetResource(ctx, k8s.VestaProjectGVR, vestaSystemNS, project); err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "project not found"})
		return
	}
	// What is in git can change any app of the project, in any of its environments.
	if refusedWith(c, h.checkEnvironments(c, project, nil, rbac.ActionWrite)) {
		return
	}
	impl, _ := h.GitProviders.Get(ref.Provider)
	reader, ok := impl.(git.FileReader)
	if !ok {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "Vesta cannot read files from " + ref.Provider})
		return
	}
	// A repository or branch that cannot be reached is worth saying now. A folder without
	// usable files is not a reason to refuse: they may be on their way.
	if _, err := reader.Head(ctx, h.connectionFor(ctx, ref, req.ConnectionID), ref, req.Branch); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	src := db.ConfigSource{ProjectID: project, ConnectionID: req.ConnectionID, Provider: ref.Provider, Host: ref.Host, Repository: ref.Path,
		Branch: req.Branch, Path: git.CleanDir(req.Path), AutoSync: req.AutoSync, Prune: req.Prune}
	created, err := h.DB.CreateConfigSource(ctx, &src)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	if !created {
		c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409, Message: "this project already syncs from that folder"})
		return
	}
	h.auditLog(c, "create_config_source", "config_source", src.ID, src.Repository, project, "",
		map[string]interface{}{"branch": src.Branch, "path": src.Path, "autoSync": src.AutoSync, "prune": src.Prune})
	h.runConfigSync(c, src, src.AutoSync, "", http.StatusCreated)
}

// findConfigSource answers the request itself when there is no such source.
func (h *Handler) findConfigSource(c *gin.Context) (db.ConfigSource, bool) {
	src, err := h.DB.GetConfigSource(c.Request.Context(), c.Param("projectId"), c.Param("sourceId"))
	if stderrors.Is(err, sql.ErrNoRows) {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "config source not found"})
		return src, false
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return src, false
	}
	return src, true
}

func (h *Handler) UpdateConfigSource(c *gin.Context) {
	src, ok := h.findConfigSource(c)
	if !ok || refusedWith(c, h.checkEnvironments(c, src.ProjectID, nil, rbac.ActionWrite)) {
		return
	}
	var req struct {
		AutoSync *bool `json:"autoSync"`
		Prune    *bool `json:"prune"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	if req.AutoSync != nil {
		src.AutoSync = *req.AutoSync
	}
	if req.Prune != nil {
		src.Prune = *req.Prune
	}
	if err := h.DB.SetConfigSourceOptions(c.Request.Context(), src); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	h.auditLog(c, "update_config_source", "config_source", src.ID, src.Repository, src.ProjectID, "",
		map[string]interface{}{"autoSync": src.AutoSync, "prune": src.Prune})
	h.respondConfigSource(c, src, http.StatusOK)
}

// DeleteConfigSource stops syncing. The apps stay as they are.
func (h *Handler) DeleteConfigSource(c *gin.Context) {
	src, ok := h.findConfigSource(c)
	if !ok || refusedWith(c, h.checkEnvironments(c, src.ProjectID, nil, rbac.ActionWrite)) {
		return
	}
	if err := h.DB.DeleteConfigSource(c.Request.Context(), src.ID); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	h.auditLog(c, "delete_config_source", "config_source", src.ID, src.Repository, src.ProjectID, "", nil)
	c.Status(http.StatusNoContent)
}

// CheckConfigSource reads git now, without applying anything.
func (h *Handler) CheckConfigSource(c *gin.Context) {
	if src, ok := h.findConfigSource(c); ok {
		h.runConfigSync(c, src, false, "", http.StatusOK)
	}
}

// SyncConfigSource makes every app match git, including settings changed in Vesta since.
func (h *Handler) SyncConfigSource(c *gin.Context) {
	var req struct {
		// Commit is the one whose differences the caller approved, if any.
		Commit string `json:"commit"`
	}
	if err := c.ShouldBindJSON(&req); err != nil && !stderrors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	src, ok := h.findConfigSource(c)
	if !ok || refusedWith(c, h.checkEnvironments(c, src.ProjectID, nil, rbac.ActionWrite)) {
		return
	}
	h.runConfigSync(c, src, true, req.Commit, http.StatusOK)
}

// runConfigSync answers with the source as it is afterwards. A problem with what is in git
// is part of that answer, not a failed request.
func (h *Handler) runConfigSync(c *gin.Context, src db.ConfigSource, apply bool, seen string, code int) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), configSyncTimeout)
	defer cancel()
	done, err := h.syncConfig(ctx, &src, apply, false, seen)
	if stderrors.Is(err, errConfigSyncBusy) || stderrors.Is(err, errConfigMoved) {
		c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409, Message: err.Error()})
		return
	}
	if err != nil && src.Error == "" {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	if apply && (len(done) > 0 || src.Error == "") {
		h.auditLog(c, "sync_config", "config_source", src.ID, src.Repository, src.ProjectID, "",
			map[string]interface{}{"commit": src.CommitSHA, "apps": done})
	}
	h.respondConfigSource(c, src, code)
}

func (h *Handler) respondConfigSource(c *gin.Context, src db.ConfigSource, code int) {
	live, err := h.projectAppSpecs(c.Request.Context(), src.ProjectID)
	if err == nil {
		var s configSourceStatus
		if s, err = h.configStatus(src, live); err == nil {
			c.JSON(code, s)
			return
		}
	}
	c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
}

// ExportConfig writes a project's apps, or the one in ?app=, as YAML to put in git.
func (h *Handler) ExportConfig(c *gin.Context) {
	project := c.Param("projectId")
	specs, err := h.projectAppSpecs(c.Request.Context(), project)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	name := project
	if app := c.Query("app"); app != "" {
		spec, ok := specs[app]
		if !ok {
			c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "app not found"})
			return
		}
		name, specs = app, map[string]map[string]interface{}{app: spec}
	}
	out, err := configsync.Export(specs)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	c.Header("Content-Disposition", `attachment; filename="`+name+`.yaml"`)
	c.Data(http.StatusOK, "application/yaml", out)
}
