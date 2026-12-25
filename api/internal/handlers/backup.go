package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kubernetes.getvesta.sh/api/internal/bundle"
	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/services"
	"kubernetes.getvesta.sh/api/internal/version"
)

// maxBackupUpload bounds a restore request. Backups are compressed before encryption.
const maxBackupUpload = 64 << 20

// restoredStateAnnotation is on an app that a restore left stopped, and holds the state it
// was in when it was backed up.
const restoredStateAnnotation = "kubernetes.getvesta.sh/restored-state"

// backupKind is a kind of Kubernetes object a backup carries.
type backupKind struct {
	kind, label string
	gvr         schema.GroupVersionResource
	cluster     bool
}

// backupKinds are in the order a restore creates them: what is referred to comes first.
// Secrets lead so that the operator finds an add-on's existing password instead of
// inventing one, and cert-manager a certificate instead of requesting it again.
var backupKinds = []backupKind{
	{"Secret", "Stored credentials and certificates", schema.GroupVersionResource{Version: "v1", Resource: "secrets"}, false},
	{"ConfigMap", "App environment variable sets", k8s.ConfigMapGVR, false},
	{"ClusterIssuer", "SSL providers", k8s.ClusterIssuerGVR, true},
	{"VestaConfig", "Platform settings", k8s.VestaConfigGVR, true},
	{"VestaProject", "Projects", k8s.VestaProjectGVR, false},
	{"VestaEnvironment", "Environment settings", k8s.VestaEnvironmentGVR, false},
	{"VestaSecretStore", "Secret stores", k8s.VestaSecretStoreGVR, false},
	{"VestaSecret", "App, shared and registry secrets", k8s.VestaSecretGVR, false},
	{"VestaMiddleware", "Middlewares", k8s.VestaMiddlewareGVR, false},
	{"VestaLogDrain", "Log drains", k8s.VestaLogDrainGVR, false},
	{"VestaAddon", "Add-ons", k8s.VestaAddonGVR, false},
	{"VestaApp", "Apps", k8s.VestaAppGVR, false},
}

func backupKindOf(kind string) *backupKind {
	for i := range backupKinds {
		if backupKinds[i].kind == kind {
			return &backupKinds[i]
		}
	}
	return nil
}

var backupTableLabels = map[string]string{
	"users": "Users", "teams": "Teams", "team_members": "Team memberships", "api_tokens": "API keys",
	"user_mfa_totp": "Authenticator apps", "user_webauthn_credentials": "Passkeys", "user_mfa_backup_codes": "Recovery codes",
	"project_members": "Project memberships", "project_env_members": "Environment roles", "git_connections": "Git connections", "config_sources": "Git config sources",
	"notification_channels": "Notification channels", "alert_rules": "Alert rules",
	"scheduled_deployments": "Scheduled deployments", "instance_settings": "Instance settings",
}

// backupNamespaces are the namespaces a set of Vesta objects gives rise to.
func (h *Handler) backupNamespaces(objects []unstructured.Unstructured) []string {
	seen := map[string]bool{}
	add := func(project, env string) {
		ns := project + "-" + env
		if project == "" || env == "" || h.reservedNamespace(ns) {
			return
		}
		seen[ns] = true
	}
	projectEnvs := map[string][]string{}
	for _, o := range objects {
		spec, _, _ := unstructuredNestedMap(o.Object, "spec")
		switch o.GetKind() {
		case "VestaProject":
			projectEnvs[o.GetName()] = specEnvironmentNames(spec)
			for _, env := range specEnvironmentNames(spec) {
				add(o.GetName(), env)
			}
		case "VestaApp":
			for _, env := range specEnvironmentNames(spec) {
				add(getNestedString(spec, "project"), env)
			}
		case "VestaEnvironment":
			add(getNestedString(spec, "project"), o.GetName())
		}
	}
	return sortedKeys(seen)
}

// reservedNamespace keeps a crafted backup from writing where Vesta's apps do not live. A
// project called "kube" with an environment called "system" is all it would take.
func (h *Handler) reservedNamespace(ns string) bool {
	switch ns {
	case vestaSystemNS, h.certManagerNamespace(), "default", "kube-system", "kube-public", "kube-node-lease":
		return true
	}
	return false
}

func (h *Handler) certManagerNamespace() string {
	if h.CertProvider == nil {
		return "cert-manager"
	}
	return h.CertProvider.Namespace()
}

// wantedSecret decides whether a Secret belongs in a backup, and equally whether a backup
// may create it. Everything the operator or Helm derives is left to them.
func (h *Handler) wantedSecret(o *unstructured.Unstructured) bool {
	name, labels := o.GetName(), o.GetLabels()
	kind, _, _ := unstructured.NestedString(o.Object, "type")
	switch kind {
	case "", "Opaque", "kubernetes.io/tls", "kubernetes.io/dockerconfigjson", "kubernetes.io/basic-auth", "kubernetes.io/ssh-auth":
	default:
		// Creating a service account token Secret would mint credentials for that account.
		return false
	}
	switch o.GetNamespace() {
	case vestaSystemNS:
		for _, prefix := range []string{"vesta-git-", "vesta-registry-", "vesta-github-app", "vesta-instance-email", "vesta-instance-identity"} {
			if strings.HasPrefix(name, prefix) {
				return true
			}
		}
		// Middleware logins and log drain credentials.
		return labels["app.kubernetes.io/managed-by"] == "vesta-api"
	case h.certManagerNamespace():
		return strings.HasPrefix(name, "vesta-ssl-") || strings.HasPrefix(name, "vesta-acme-")
	}
	if labels["app.kubernetes.io/component"] == "addon" {
		return true
	}
	if _, temporary := labels["cert-manager.io/next-private-key"]; temporary {
		return false
	}
	return wantedByUser(o)
}

// wantedByUser reports an object in a project's namespace that nothing would recreate.
func wantedByUser(o *unstructured.Unstructured) bool {
	for _, owner := range o.GetOwnerReferences() {
		// cert-manager can be set to own its certificates' Secrets. Those are still worth
		// having: with them, https works before anything has been issued.
		if owner.Kind != "Certificate" {
			return false
		}
	}
	switch o.GetLabels()["app.kubernetes.io/managed-by"] {
	case "vesta-operator", "Helm":
		return false
	}
	return o.GetName() != "kube-root-ca.crt"
}

// portable reduces an object to what can be created in another cluster.
func portable(o *unstructured.Unstructured) *unstructured.Unstructured {
	out := &unstructured.Unstructured{Object: map[string]interface{}{}}
	for k, v := range o.Object {
		if k != "metadata" && k != "status" {
			out.Object[k] = v
		}
	}
	out.SetName(o.GetName())
	out.SetNamespace(o.GetNamespace())
	out.SetLabels(o.GetLabels())
	annotations := map[string]string{}
	for k, v := range o.GetAnnotations() {
		if !strings.HasPrefix(k, "kubectl.kubernetes.io/") {
			annotations[k] = v
		}
	}
	if len(annotations) > 0 {
		out.SetAnnotations(annotations)
	}
	// What an app can be rolled back to is kept only in its status.
	if history, ok, _ := unstructured.NestedSlice(o.Object, "status", "deploymentHistory"); ok && o.GetKind() == "VestaApp" {
		_ = unstructured.SetNestedSlice(out.Object, history, "status", "deploymentHistory")
	}
	return out
}

func absent(err error) bool { return k8serrors.IsNotFound(err) || meta.IsNoMatchError(err) }

// collectObjects gathers every object a backup carries. Anything unreadable is an error: a
// backup that quietly lacks something is found out about at the worst possible time.
func (h *Handler) collectObjects(ctx context.Context) ([]unstructured.Unstructured, error) {
	client := h.K8s.Bulk()
	byKind := map[string][]unstructured.Unstructured{}
	var vesta []unstructured.Unstructured
	for _, k := range backupKinds {
		if k.kind == "Secret" || k.kind == "ConfigMap" {
			continue
		}
		list, err := client.ListResources(ctx, k.gvr, "", "")
		if k.kind == "ClusterIssuer" && absent(err) {
			continue // cert-manager is not installed
		}
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", k.kind, err)
		}
		for i := range list.Items {
			o := &list.Items[i]
			if k.kind == "ClusterIssuer" && !services.ProviderFromIssuer(o, "").Managed {
				continue
			}
			if o.GetKind() == "" {
				o.SetKind(k.kind)
			}
			byKind[k.kind] = append(byKind[k.kind], *o)
		}
		vesta = append(vesta, byKind[k.kind]...)
	}

	derived := map[string]bool{}
	for _, s := range byKind["VestaSecret"] {
		derived[s.GetNamespace()+"/"+s.GetName()] = true
	}
	secrets, configMaps := backupKindOf("Secret"), backupKindOf("ConfigMap")
	for _, ns := range append([]string{vestaSystemNS, h.certManagerNamespace()}, h.backupNamespaces(vesta)...) {
		list, err := client.ListResources(ctx, secrets.gvr, ns, "")
		if err != nil {
			return nil, fmt.Errorf("reading secrets in %s: %w", ns, err)
		}
		for i := range list.Items {
			o := &list.Items[i]
			o.SetKind("Secret")
			o.SetAPIVersion("v1")
			if h.wantedSecret(o) && !derived[ns+"/"+o.GetName()] {
				byKind["Secret"] = append(byKind["Secret"], *o)
			}
		}
		if h.reservedNamespace(ns) {
			continue
		}
		list, err = client.ListResources(ctx, configMaps.gvr, ns, "")
		if err != nil {
			return nil, fmt.Errorf("reading config maps in %s: %w", ns, err)
		}
		for i := range list.Items {
			o := &list.Items[i]
			o.SetKind("ConfigMap")
			o.SetAPIVersion("v1")
			if wantedByUser(o) {
				byKind["ConfigMap"] = append(byKind["ConfigMap"], *o)
			}
		}
	}

	var out []unstructured.Unstructured
	for _, k := range backupKinds {
		for i := range byKind[k.kind] {
			out = append(out, *portable(&byKind[k.kind][i]))
		}
	}
	return out, nil
}

// CreateBackup returns the whole installation as one encrypted file.
func (h *Handler) CreateBackup(c *gin.Context) {
	var req struct {
		Passphrase string `json:"passphrase"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	if err := bundle.CheckPassphrase(req.Passphrase); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	backup, err := h.collectBackup(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "No backup was made: " + err.Error()})
		return
	}
	file, err := bundle.SealBackup(req.Passphrase, backup)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	h.auditLog(c, "create_backup", "platform", "backup", "", "", "",
		map[string]interface{}{"objects": len(backup.Objects), "users": len(backup.Tables["users"])})
	c.JSON(http.StatusOK, file)
}

func (h *Handler) collectBackup(ctx context.Context) (*bundle.Backup, error) {
	objects, err := h.collectObjects(ctx)
	if err != nil {
		return nil, err
	}
	backup := &bundle.Backup{VestaVersion: version.Version, TOTP: map[string]string{}}
	for i := range objects {
		raw, err := json.Marshal(objects[i].Object)
		if err != nil {
			return nil, err
		}
		backup.Objects = append(backup.Objects, raw)
	}
	if backup.Tables, err = h.DB.ExportTables(ctx); err != nil {
		return nil, err
	}
	for _, row := range backup.Tables["user_mfa_totp"] {
		userID, _ := row["user_id"].(string)
		sealed, _ := row["secret_ciphertext"].(string)
		row["secret_ciphertext"] = ""
		cipher := totpCipher()
		if cipher == nil {
			continue // cannot be used here either; the restore says so
		}
		secret, err := cipher.Decrypt(sealed, userID)
		if err != nil {
			log.Printf("[backup] an authenticator app could not be read and is left out: %v", err)
			continue
		}
		backup.TOTP[userID] = string(secret)
	}
	return backup, nil
}

type restoreItem struct {
	Name     string `json:"name"`
	Created  int    `json:"created"`
	Existing int    `json:"existing"`
}

type restoreFailure struct {
	Object string `json:"object"`
	Error  string `json:"error"`
}

type restoreResult struct {
	Preview      bool             `json:"preview"`
	CreatedAt    string           `json:"createdAt"`
	VestaVersion string           `json:"vestaVersion,omitempty"`
	Items        []restoreItem    `json:"items"`
	Failed       []restoreFailure `json:"failed"`
	Warnings     []string         `json:"warnings"`
	// StoppedApps is how many apps were left stopped that were not stopped before.
	StoppedApps int `json:"stoppedApps"`
}

// RestoreBackup adds a backup's contents to this installation. Nothing that exists is
// changed, so it can be run again after a failure.
func (h *Handler) RestoreBackup(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBackupUpload)
	var req struct {
		Passphrase string             `json:"passphrase"`
		Backup     *bundle.BackupFile `json:"backup"`
		// Preview reports what would happen and changes nothing.
		Preview bool `json:"preview"`
		// StartApps brings apps back in the state they were in, rather than stopped.
		StartApps bool `json:"startApps"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "could not read the backup file: " + err.Error()})
		return
	}
	backup, err := bundle.OpenBackup(req.Passphrase, req.Backup)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	// Closing the browser must not stop a restore halfway.
	result, err := h.restore(context.WithoutCancel(c.Request.Context()), backup, req.Preview, req.StartApps)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "Nothing was restored: " + err.Error()})
		return
	}
	if !req.Preview {
		h.auditLog(c, "restore_backup", "platform", "backup", "", "", "",
			map[string]interface{}{"backupCreatedAt": result.CreatedAt, "failed": len(result.Failed), "startApps": req.StartApps})
	}
	c.JSON(http.StatusOK, result)
}

func (h *Handler) restore(ctx context.Context, backup *bundle.Backup, preview, startApps bool) (*restoreResult, error) {
	result := &restoreResult{Preview: preview, CreatedAt: backup.CreatedAt, VestaVersion: backup.VestaVersion,
		Items: []restoreItem{}, Failed: []restoreFailure{}, Warnings: []string{}}

	objects, err := h.checkBackupObjects(backup.Objects)
	if err != nil {
		return nil, err
	}

	h.restoreTOTP(backup, result)
	tables, _, err := h.DB.ImportTables(ctx, backup.Tables, preview)
	if err != nil {
		return nil, err
	}

	client := h.K8s.Bulk()
	namespaceProblem := map[string]error{}
	if !preview {
		for _, ns := range h.backupNamespaces(objects) {
			if err := client.EnsureNamespace(ctx, ns); err != nil {
				namespaceProblem[ns] = err
				result.Failed = append(result.Failed, restoreFailure{"namespace " + ns, err.Error()})
			}
		}
	}

	counts := map[string]*restoreItem{}
	var addons []string
	for i := range objects {
		o := &objects[i]
		k := backupKindOf(o.GetKind())
		item := counts[k.kind]
		if item == nil {
			item = &restoreItem{Name: k.label}
			counts[k.kind] = item
		}
		if namespaceProblem[o.GetNamespace()] != nil {
			continue // reported once for the namespace
		}
		if k.kind == "VestaConfig" {
			h.restoreConfig(ctx, client, o, item, result)
			continue
		}

		stopped := k.kind == "VestaApp" && !startApps && holdRestored(o)
		created, err := restoreObject(ctx, client, k, o, preview)
		switch {
		case err != nil && k.kind == "ClusterIssuer" && absent(err):
			result.Warnings = append(result.Warnings, fmt.Sprintf("The SSL provider %q was skipped because cert-manager is not installed. Install it, then restore again.", o.GetName()))
		case err != nil:
			result.Failed = append(result.Failed, restoreFailure{strings.Trim(k.kind+" "+o.GetNamespace()+"/"+o.GetName(), "/"), firstLineOf(err.Error())})
		case created:
			item.Created++
			if stopped {
				result.StoppedApps++
			}
			if k.kind == "VestaAddon" {
				addons = append(addons, o.GetName())
			}
		default:
			item.Existing++
		}
	}

	for i := len(backupKinds) - 1; i >= 0; i-- {
		if item := counts[backupKinds[i].kind]; item != nil {
			result.Items = append(result.Items, *item)
		}
	}
	for _, t := range tables {
		if t.Created+t.Existing > 0 {
			result.Items = append(result.Items, restoreItem{backupTableLabels[t.Table], t.Created, t.Existing})
		}
	}
	if len(addons) > 0 {
		sort.Strings(addons)
		result.Warnings = append(result.Warnings, "Add-ons start empty, because a backup does not hold their data. Load it before starting your apps: "+strings.Join(addons, ", ")+".")
	}
	return result, nil
}

// checkBackupObjects refuses a backup that holds anything Vesta would not have put in one.
// Holding the passphrase proves only that someone made the file, not that Vesta did.
func (h *Handler) checkBackupObjects(raw []json.RawMessage) ([]unstructured.Unstructured, error) {
	var out []unstructured.Unstructured
	for _, r := range raw {
		var o unstructured.Unstructured
		if err := o.UnmarshalJSON(r); err != nil {
			return nil, fmt.Errorf("the backup holds an unreadable object: %w", err)
		}
		out = append(out, *portable(&o))
	}
	namespaces := map[string]bool{vestaSystemNS: true}
	for _, ns := range h.backupNamespaces(out) {
		namespaces[ns] = true
	}
	for i := range out {
		o := &out[i]
		k := backupKindOf(o.GetKind())
		ok := k != nil && o.GroupVersionKind().Group == k.gvr.Group && o.GetName() != ""
		switch {
		case !ok:
		case k.cluster:
			ok = o.GetNamespace() == ""
		case k.kind == "Secret":
			ok = h.wantedSecret(o) && (namespaces[o.GetNamespace()] || o.GetNamespace() == h.certManagerNamespace())
		case k.kind == "ConfigMap":
			ok = wantedByUser(o) && namespaces[o.GetNamespace()] && o.GetNamespace() != vestaSystemNS
		default:
			ok = namespaces[o.GetNamespace()]
		}
		if !ok {
			return nil, fmt.Errorf("the backup holds something Vesta does not back up: %s %s/%s", o.GetKind(), o.GetNamespace(), o.GetName())
		}
	}
	return out, nil
}

// restoreTOTP re-encrypts authenticator secrets with this installation's key.
func (h *Handler) restoreTOTP(backup *bundle.Backup, result *restoreResult) {
	var kept []map[string]interface{}
	lost := 0
	for _, row := range backup.Tables["user_mfa_totp"] {
		userID, _ := row["user_id"].(string)
		secret, cipher := backup.TOTP[userID], totpCipher()
		if secret == "" || cipher == nil {
			lost++
			continue
		}
		sealed, err := cipher.Encrypt([]byte(secret), userID)
		if err != nil {
			lost++
			continue
		}
		row["secret_ciphertext"] = sealed
		kept = append(kept, row)
	}
	backup.Tables["user_mfa_totp"] = kept
	if lost > 0 {
		result.Warnings = append(result.Warnings, fmt.Sprintf("%d authenticator app(s) could not be restored. Those users can sign in without one until they set it up again.", lost))
	}
}

// restoreObject creates an object, and reports false when it already exists.
func restoreObject(ctx context.Context, client *k8s.Client, k *backupKind, o *unstructured.Unstructured, preview bool) (bool, error) {
	resource := client.Dynamic.Resource(k.gvr)
	target := resource.Namespace(o.GetNamespace())
	if preview {
		var err error
		if k.cluster {
			_, err = resource.Get(ctx, o.GetName(), metav1.GetOptions{})
		} else {
			_, err = target.Get(ctx, o.GetName(), metav1.GetOptions{})
		}
		if k8serrors.IsNotFound(err) {
			return true, nil
		}
		return false, err
	}

	history, hasHistory, _ := unstructured.NestedSlice(o.Object, "status", "deploymentHistory")
	delete(o.Object, "status")
	var err error
	if k.cluster {
		_, err = resource.Create(ctx, o, metav1.CreateOptions{})
	} else {
		_, err = target.Create(ctx, o, metav1.CreateOptions{})
	}
	if k8serrors.IsAlreadyExists(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if hasHistory {
		patch, _ := json.Marshal(map[string]interface{}{"status": map[string]interface{}{"deploymentHistory": history}})
		if _, err := client.PatchResourceStatus(ctx, k.gvr, o.GetNamespace(), o.GetName(), patch); err != nil {
			log.Printf("[backup] restoring the deploy history of %s: %v", o.GetName(), err)
		}
	}
	return true, nil
}

// holdRestored makes an app come back stopped, with its cron jobs held, and remembers the
// state it was in. It reports false for one that was stopped anyway.
func holdRestored(app *unstructured.Unstructured) bool {
	state, _, _ := unstructured.NestedString(app.Object, "spec", "desiredState")
	if state == "stopped" {
		return false
	}
	if state == "" {
		state = "running"
	}
	_ = unstructured.SetNestedField(app.Object, "stopped", "spec", "desiredState")
	annotations := app.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[awaitingFirstStartAnnotation] = "true"
	annotations[restoredStateAnnotation] = state
	app.SetAnnotations(annotations)
	return true
}

// restoreConfig fills in platform settings this installation does not have. One that is set
// here describes this cluster, such as its domain, and is reported instead.
func (h *Handler) restoreConfig(ctx context.Context, client *k8s.Client, o *unstructured.Unstructured, item *restoreItem, result *restoreResult) {
	fail := func(err error) {
		result.Failed = append(result.Failed, restoreFailure{"platform settings", firstLineOf(err.Error())})
	}
	list, err := client.ListResources(ctx, k8s.VestaConfigGVR, "", "")
	if err != nil {
		fail(err)
		return
	}
	if len(list.Items) != 1 {
		fail(fmt.Errorf("expected one VestaConfig, found %d", len(list.Items)))
		return
	}
	theirs, _, _ := unstructuredNestedMap(o.Object, "spec")
	ours, _, _ := unstructuredNestedMap(list.Items[0].Object, "spec")
	missing := map[string]interface{}{}
	var different []string
	for _, key := range sortedKeys(theirs) {
		if have, ok := ours[key]; !ok {
			missing[key] = theirs[key]
		} else if a, _ := json.Marshal(have); string(a) != jsonString(theirs[key]) {
			different = append(different, key)
		}
	}
	if len(different) > 0 {
		result.Warnings = append(result.Warnings, "These platform settings differ and were left as they are here: "+strings.Join(different, ", ")+". Change them under Settings if you want the backup's.")
	}
	if len(missing) == 0 {
		item.Existing++
		return
	}
	if !result.Preview {
		patch, _ := json.Marshal(map[string]interface{}{"spec": missing})
		if _, err := client.PatchClusterResource(ctx, k8s.VestaConfigGVR, list.Items[0].GetName(), patch); err != nil {
			fail(err)
			return
		}
	}
	item.Created++
}

func jsonString(v interface{}) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// StartRestoredApps puts every app a restore left stopped back in the state it was in.
func (h *Handler) StartRestoredApps(c *gin.Context) {
	ctx := context.WithoutCancel(c.Request.Context())
	client := h.K8s.Bulk()
	apps, err := client.ListResources(ctx, k8s.VestaAppGVR, vestaSystemNS, "")
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	started, failed := []string{}, []restoreFailure{}
	for _, app := range apps.Items {
		state := waitingRestored(&app)
		if state == "" {
			continue
		}
		patch, _ := json.Marshal(map[string]interface{}{
			"metadata": map[string]interface{}{"annotations": map[string]interface{}{awaitingFirstStartAnnotation: nil, restoredStateAnnotation: nil}},
			"spec":     map[string]interface{}{"desiredState": state},
		})
		if _, err := client.PatchResource(ctx, k8s.VestaAppGVR, vestaSystemNS, app.GetName(), patch); err != nil {
			failed = append(failed, restoreFailure{app.GetName(), firstLineOf(err.Error())})
			continue
		}
		started = append(started, app.GetName())
	}
	h.auditLog(c, "start_restored_apps", "platform", "backup", "", "", "", map[string]interface{}{"started": len(started)})
	c.JSON(http.StatusOK, gin.H{"started": started, "failed": failed})
}

// waitingRestored returns the state a restored app is to go back to, or "" for one that is
// not waiting: never restored, or started by hand since.
func waitingRestored(app *unstructured.Unstructured) string {
	a := app.GetAnnotations()
	if a[awaitingFirstStartAnnotation] != "true" {
		return ""
	}
	if s := a[restoredStateAnnotation]; s == "running" || s == "sleeping" {
		return s
	}
	return ""
}

// GetBackupStatus says how many restored apps are waiting to be started.
func (h *Handler) GetBackupStatus(c *gin.Context) {
	apps, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, "")
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	waiting := []string{}
	for i := range apps.Items {
		if waitingRestored(&apps.Items[i]) != "" {
			waiting = append(waiting, apps.Items[i].GetName())
		}
	}
	c.JSON(http.StatusOK, gin.H{"waitingApps": waiting})
}
