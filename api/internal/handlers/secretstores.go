package handlers

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/util/retry"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
)

// Secret stores: Vault or OpenBao servers that shared secrets can take their values from.
//
// The API only records what an administrator entered. The operator is what connects, so
// whether a store works is read from the status it writes, a second or so later.

const (
	// Both match the operator's.
	syncRequestAnnotation = "kubernetes.getvesta.sh/sync-request"
	storeCredentialKey    = "credential"
)

func storeCredentialName(store string) string { return "vesta-store-" + store }

var (
	storeNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,48}[a-z0-9])?$`)
	storeMethods     = []string{"token", "approle", "kubernetes"}
)

type secretStoreRequest struct {
	Name           string   `json:"name"`
	Address        string   `json:"address"`
	Namespace      string   `json:"namespace"`
	Mount          string   `json:"mount"`
	KVVersion      int64    `json:"kvVersion"`
	CABundle       string   `json:"caBundle"`
	AuthMethod     string   `json:"authMethod"`
	AuthMount      string   `json:"authMount"`
	Role           string   `json:"role"`
	Credential     string   `json:"credential"` // write-only
	AllProjects    bool     `json:"allProjects"`
	Projects       []string `json:"projects"`
	PathPrefix     string   `json:"pathPrefix"`
	RefreshSeconds int64    `json:"refreshSeconds"`
}

// checkStorePath refuses paths the operator would refuse later, where the reason is easier
// to miss.
func checkStorePath(what, path string) error {
	for _, part := range strings.Split(strings.Trim(path, "/"), "/") {
		if part == "" || part == "." || part == ".." || strings.ContainsFunc(part, func(r rune) bool { return r < ' ' || r == 0x7f }) {
			return fmt.Errorf("%s %q is not a valid path", what, path)
		}
	}
	return nil
}

func (r *secretStoreRequest) normalize() error {
	r.Address = strings.TrimRight(strings.TrimSpace(r.Address), "/")
	u, err := url.Parse(r.Address)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("the address must look like https://vault.example.com")
	}
	if strings.HasSuffix(u.Path, "/v1") {
		return fmt.Errorf("leave /v1 out of the address")
	}
	if !slices.Contains(storeMethods, r.AuthMethod) {
		return fmt.Errorf("choose how to sign in: %s", strings.Join(storeMethods, ", "))
	}
	r.Credential = strings.TrimSpace(r.Credential)
	r.Role = strings.TrimSpace(r.Role)
	switch r.AuthMethod {
	case "approle":
		if r.Role == "" {
			return fmt.Errorf("AppRole needs a role ID")
		}
	case "kubernetes":
		if r.Role == "" {
			return fmt.Errorf("kubernetes sign-in needs a role")
		}
		r.Credential = ""
	case "token":
		r.Role = ""
	}
	if r.KVVersion != 0 && r.KVVersion != 1 && r.KVVersion != 2 {
		return fmt.Errorf("the key/value engine version is 1 or 2")
	}
	if r.RefreshSeconds != 0 && (r.RefreshSeconds < 30 || r.RefreshSeconds > 7*24*3600) {
		return fmt.Errorf("the refresh interval must be between 30 seconds and 7 days")
	}
	for what, p := range map[string]*string{"engine mount": &r.Mount, "sign-in mount": &r.AuthMount, "path prefix": &r.PathPrefix} {
		*p = strings.Trim(strings.TrimSpace(*p), "/")
		if *p == "" {
			continue
		}
		if err := checkStorePath(what, *p); err != nil {
			return err
		}
	}
	if r.CABundle = strings.TrimSpace(r.CABundle); r.CABundle != "" {
		if block, _ := pem.Decode([]byte(r.CABundle)); block == nil || block.Type != "CERTIFICATE" {
			return fmt.Errorf("the CA certificate must be in PEM format, starting with -----BEGIN CERTIFICATE-----")
		}
	}
	if r.AllProjects {
		r.Projects = nil
	}
	return nil
}

func (r *secretStoreRequest) spec(credentialRef map[string]interface{}) map[string]interface{} {
	auth := map[string]interface{}{"method": r.AuthMethod}
	vault := map[string]interface{}{"address": r.Address, "auth": auth}
	spec := map[string]interface{}{"provider": "vault", "vault": vault}
	put := func(m map[string]interface{}, key, value string) {
		if value != "" {
			m[key] = value
		}
	}
	put(auth, "mountPath", r.AuthMount)
	put(auth, "role", r.Role)
	if credentialRef != nil {
		auth["credentialRef"] = credentialRef
	}
	put(vault, "namespace", strings.Trim(strings.TrimSpace(r.Namespace), "/"))
	put(vault, "mount", r.Mount)
	put(vault, "caBundle", r.CABundle)
	if r.KVVersion != 0 {
		vault["kvVersion"] = r.KVVersion
	}
	put(spec, "pathPrefix", r.PathPrefix)
	if r.RefreshSeconds != 0 {
		spec["refreshSeconds"] = r.RefreshSeconds
	}
	if r.AllProjects {
		spec["allProjects"] = true
	}
	if len(r.Projects) > 0 {
		projects := make([]interface{}, 0, len(r.Projects))
		for _, p := range r.Projects {
			projects = append(projects, p)
		}
		spec["projects"] = projects
	}
	return spec
}

func storeView(o *unstructured.Unstructured) gin.H {
	str := func(fields ...string) string { s, _, _ := unstructured.NestedString(o.Object, fields...); return s }
	num := func(fields ...string) int64 { n, _, _ := unstructured.NestedInt64(o.Object, fields...); return n }
	flag := func(fields ...string) bool { b, _, _ := unstructured.NestedBool(o.Object, fields...); return b }
	projects, _, _ := unstructured.NestedStringSlice(o.Object, "spec", "projects")
	if projects == nil {
		projects = []string{}
	}
	return gin.H{
		"name":           o.GetName(),
		"address":        str("spec", "vault", "address"),
		"namespace":      str("spec", "vault", "namespace"),
		"mount":          str("spec", "vault", "mount"),
		"kvVersion":      num("spec", "vault", "kvVersion"),
		"caBundle":       str("spec", "vault", "caBundle"),
		"authMethod":     str("spec", "vault", "auth", "method"),
		"authMount":      str("spec", "vault", "auth", "mountPath"),
		"role":           str("spec", "vault", "auth", "role"),
		"hasCredential":  str("spec", "vault", "auth", "credentialRef", "name") != "",
		"allProjects":    flag("spec", "allProjects"),
		"projects":       projects,
		"pathPrefix":     str("spec", "pathPrefix"),
		"refreshSeconds": num("spec", "refreshSeconds"),
		// Still being looked at, rather than broken, until the operator has seen this
		// version of the settings.
		"checking": num("status", "observedGeneration") != o.GetGeneration() ||
			str("status", "syncRequest") != o.GetAnnotations()[syncRequestAnnotation],
		"ready":          flag("status", "ready"),
		"message":        str("status", "message"),
		"checkedAt":      str("status", "checkedAt"),
		"tokenExpiresAt": str("status", "tokenExpiresAt"),
	}
}

func newSyncRequest() string { return strconv.FormatInt(time.Now().UnixNano(), 36) }

// externalRef returns where a VestaSecret's values come from, or nil when Vesta holds them.
func externalRef(spec map[string]interface{}) map[string]interface{} {
	ref, _ := spec["externalSecret"].(map[string]interface{})
	return ref
}

// storeUsers maps each store to the secrets that read from it.
func (h *Handler) storeUsers(ctx context.Context) (map[string][]unstructured.Unstructured, error) {
	list, err := h.K8s.ListResources(ctx, k8s.VestaSecretGVR, "", "")
	if err != nil {
		return nil, err
	}
	users := map[string][]unstructured.Unstructured{}
	for _, o := range list.Items {
		spec, _, _ := unstructuredNestedMap(o.Object, "spec")
		if ref := externalRef(spec); ref != nil {
			store := getNestedString(ref, "store")
			users[store] = append(users[store], o)
		}
	}
	return users, nil
}

func storeUserNames(secrets []unstructured.Unstructured) []string {
	seen := map[string]bool{}
	for _, o := range secrets {
		seen[o.GetNamespace()+"/"+o.GetName()] = true
	}
	return sortedKeys(seen)
}

func storeError(c *gin.Context, err error) {
	code, message := http.StatusInternalServerError, err.Error()
	switch {
	case k8serrors.IsNotFound(err):
		code, message = http.StatusNotFound, "secret store not found"
	case k8serrors.IsAlreadyExists(err):
		code, message = http.StatusConflict, "a secret store with this name already exists"
	case k8serrors.IsConflict(err):
		code = http.StatusConflict
	}
	c.JSON(code, models.ErrorResponse{Code: code, Message: message})
}

func (h *Handler) ListSecretStores(c *gin.Context) {
	list, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaSecretStoreGVR, vestaSystemNS, "")
	if err != nil {
		storeError(c, err)
		return
	}
	users, err := h.storeUsers(c.Request.Context())
	if err != nil {
		storeError(c, err)
		return
	}
	items := make([]gin.H, 0, len(list.Items))
	for i := range list.Items {
		view := storeView(&list.Items[i])
		view["usedBy"] = storeUserNames(users[list.Items[i].GetName()])
		items = append(items, view)
	}
	sort.Slice(items, func(i, j int) bool { return items[i]["name"].(string) < items[j]["name"].(string) })
	c.JSON(http.StatusOK, models.ListResponse{Items: items, Total: len(items)})
}

// writeStoreCredential keeps a token or secret ID in a Kubernetes Secret, so that it is in
// neither the store object nor anything that lists it.
func (h *Handler) writeStoreCredential(ctx context.Context, store, credential string) error {
	secrets := h.K8s.Clientset.CoreV1().Secrets(vestaSystemNS)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: storeCredentialName(store), Namespace: vestaSystemNS,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by":   "vesta-api",
				"kubernetes.getvesta.sh/purpose": "secret-store",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{storeCredentialKey: []byte(credential)},
	}
	_, err := secrets.Create(ctx, secret, metav1.CreateOptions{})
	if k8serrors.IsAlreadyExists(err) {
		_, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
	}
	if err != nil {
		return fmt.Errorf("storing the credential: %w", err)
	}
	return nil
}

func storeCredentialRef(store string) map[string]interface{} {
	return map[string]interface{}{"name": storeCredentialName(store), "key": storeCredentialKey}
}

func (h *Handler) CreateSecretStore(c *gin.Context) {
	var req secretStoreRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	err := req.normalize()
	if err == nil && !storeNamePattern.MatchString(req.Name) {
		err = fmt.Errorf("the name may have up to 50 lowercase letters, digits and dashes")
	}
	if err == nil && req.AuthMethod != "kubernetes" && req.Credential == "" {
		err = fmt.Errorf("enter the %s", credentialLabel(req.AuthMethod))
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	ctx := c.Request.Context()

	// Looked up first, because storing the credential would overwrite an existing store's.
	if _, err := h.K8s.GetResource(ctx, k8s.VestaSecretStoreGVR, vestaSystemNS, req.Name); err == nil {
		c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409, Message: "a secret store with this name already exists"})
		return
	} else if !k8serrors.IsNotFound(err) {
		storeError(c, err)
		return
	}
	var ref map[string]interface{}
	if req.Credential != "" {
		if err := h.writeStoreCredential(ctx, req.Name, req.Credential); err != nil {
			storeError(c, err)
			return
		}
		ref = storeCredentialRef(req.Name)
	}
	created, err := h.K8s.CreateResource(ctx, k8s.VestaSecretStoreGVR, vestaSystemNS, map[string]interface{}{
		"apiVersion": "kubernetes.getvesta.sh/v1alpha1",
		"kind":       "VestaSecretStore",
		"metadata":   map[string]interface{}{"name": req.Name, "namespace": vestaSystemNS},
		"spec":       req.spec(ref),
	})
	if err != nil {
		storeError(c, err)
		return
	}
	h.auditLog(c, "create_secret_store", "secret_store", req.Name, req.Name, "", "",
		map[string]interface{}{"address": req.Address, "authMethod": req.AuthMethod, "allProjects": req.AllProjects, "projects": req.Projects})
	c.JSON(http.StatusCreated, storeView(created))
}

func credentialLabel(method string) string {
	if method == "approle" {
		return "secret ID"
	}
	return "token"
}

func (h *Handler) UpdateSecretStore(c *gin.Context) {
	name := c.Param("name")
	var req secretStoreRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	if err := req.normalize(); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	ctx := c.Request.Context()
	existing, err := h.K8s.GetResource(ctx, k8s.VestaSecretStoreGVR, vestaSystemNS, name)
	if err != nil {
		storeError(c, err)
		return
	}
	old := storeView(existing)

	var ref map[string]interface{}
	switch {
	case req.AuthMethod == "kubernetes":
	case req.Credential != "":
		if err := h.writeStoreCredential(ctx, name, req.Credential); err != nil {
			storeError(c, err)
			return
		}
		ref = storeCredentialRef(name)
	case old["hasCredential"] == true && old["authMethod"] == req.AuthMethod && old["address"] == req.Address:
		ref = storeCredentialRef(name)
	default:
		// Includes a changed address: the stored credential was given to one server, and is
		// not sent to another without being entered again.
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400,
			Message: fmt.Sprintf("enter the %s again, because the address or the way to sign in changed", credentialLabel(req.AuthMethod))})
		return
	}

	var updated *unstructured.Unstructured
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		store, err := h.K8s.GetResource(ctx, k8s.VestaSecretStoreGVR, vestaSystemNS, name)
		if err != nil {
			return err
		}
		store.Object["spec"] = req.spec(ref)
		// A new credential alone changes nothing the operator would notice.
		annotations := store.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[syncRequestAnnotation] = newSyncRequest()
		store.SetAnnotations(annotations)
		updated, err = h.K8s.UpdateResource(ctx, k8s.VestaSecretStoreGVR, vestaSystemNS, store)
		return err
	})
	if err != nil {
		storeError(c, err)
		return
	}
	if ref == nil {
		_ = h.K8s.Clientset.CoreV1().Secrets(vestaSystemNS).Delete(ctx, storeCredentialName(name), metav1.DeleteOptions{})
	}
	if users, err := h.storeUsers(ctx); err == nil {
		h.requestSync(ctx, users[name])
	}
	h.auditLog(c, "update_secret_store", "secret_store", name, name, "", "",
		map[string]interface{}{"address": req.Address, "authMethod": req.AuthMethod, "newCredential": req.Credential != "", "allProjects": req.AllProjects, "projects": req.Projects})
	c.JSON(http.StatusOK, storeView(updated))
}

func (h *Handler) DeleteSecretStore(c *gin.Context) {
	name := c.Param("name")
	ctx := c.Request.Context()
	users, err := h.storeUsers(ctx)
	if err != nil {
		storeError(c, err)
		return
	}
	if used := storeUserNames(users[name]); len(used) > 0 {
		c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409,
			Message: "still used by " + strings.Join(used, ", ") + ". Delete those shared secrets first."})
		return
	}
	if err := h.K8s.DeleteResource(ctx, k8s.VestaSecretStoreGVR, vestaSystemNS, name); err != nil {
		storeError(c, err)
		return
	}
	_ = h.K8s.Clientset.CoreV1().Secrets(vestaSystemNS).Delete(ctx, storeCredentialName(name), metav1.DeleteOptions{})
	h.auditLog(c, "delete_secret_store", "secret_store", name, name, "", "", nil)
	c.Status(http.StatusNoContent)
}

func syncRequestPatch() []byte {
	patch, _ := json.Marshal(map[string]interface{}{"metadata": map[string]interface{}{
		"annotations": map[string]interface{}{syncRequestAnnotation: newSyncRequest()}}})
	return patch
}

// CheckSecretStore asks the operator to try the store again now.
func (h *Handler) CheckSecretStore(c *gin.Context) {
	if _, err := h.K8s.PatchResource(c.Request.Context(), k8s.VestaSecretStoreGVR, vestaSystemNS, c.Param("name"), syncRequestPatch()); err != nil {
		storeError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"status": "checking"})
}

// requestSync asks the operator to read secrets again now, and returns how many it asked for.
func (h *Handler) requestSync(ctx context.Context, secrets []unstructured.Unstructured) int {
	asked := 0
	for _, o := range secrets {
		if _, err := h.K8s.PatchResource(ctx, k8s.VestaSecretGVR, o.GetNamespace(), o.GetName(), syncRequestPatch()); err == nil {
			asked++
		}
	}
	return asked
}

// storeOpenTo reports whether a project may use a store.
func storeOpenTo(store *unstructured.Unstructured, project string) bool {
	if all, _, _ := unstructured.NestedBool(store.Object, "spec", "allProjects"); all {
		return true
	}
	projects, _, _ := unstructured.NestedStringSlice(store.Object, "spec", "projects")
	return slices.Contains(projects, project)
}

// ListProjectSecretStores lists the stores a project may use, with no connection details.
func (h *Handler) ListProjectSecretStores(c *gin.Context) {
	project := c.Param("projectId")
	list, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaSecretStoreGVR, vestaSystemNS, "")
	if err != nil {
		storeError(c, err)
		return
	}
	items := []gin.H{}
	for i := range list.Items {
		store := &list.Items[i]
		if !storeOpenTo(store, project) {
			continue
		}
		view := storeView(store)
		items = append(items, gin.H{
			"name":       store.GetName(),
			"ready":      view["ready"],
			"pathPrefix": strings.ReplaceAll(view["pathPrefix"].(string), "{project}", project),
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i]["name"].(string) < items[j]["name"].(string) })
	c.JSON(http.StatusOK, models.ListResponse{Items: items, Total: len(items)})
}

// externalSource is where a shared secret takes its values from.
type externalSource struct {
	Store string        `json:"store"`
	Path  string        `json:"path"`
	Keys  []externalKey `json:"keys"`
}

type externalKey struct {
	RemoteKey string `json:"remoteKey"`
	LocalKey  string `json:"localKey,omitempty"`
}

// resolve checks the source and returns what goes into the VestaSecret.
func (e *externalSource) resolve(ctx context.Context, h *Handler, project string) (map[string]interface{}, error) {
	e.Path = strings.Trim(strings.TrimSpace(e.Path), "/")
	if e.Store == "" || e.Path == "" {
		return nil, fmt.Errorf("choose a secret store and enter the path to read")
	}
	if err := checkStorePath("the path", e.Path); err != nil {
		return nil, err
	}
	store, err := h.K8s.GetResource(ctx, k8s.VestaSecretStoreGVR, vestaSystemNS, e.Store)
	if err != nil && !k8serrors.IsNotFound(err) {
		return nil, err
	}
	// One answer for both, so this does not reveal which stores exist.
	if err != nil || !storeOpenTo(store, project) {
		return nil, fmt.Errorf("project %q has no secret store called %q", project, e.Store)
	}

	ref := map[string]interface{}{"store": e.Store, "path": e.Path}
	seen := map[string]bool{}
	var names []string
	var keys []interface{}
	for _, k := range e.Keys {
		k.RemoteKey, k.LocalKey = strings.TrimSpace(k.RemoteKey), strings.TrimSpace(k.LocalKey)
		if k.RemoteKey == "" {
			return nil, fmt.Errorf("a key to read has no name")
		}
		name := k.LocalKey
		entry := map[string]interface{}{"remoteKey": k.RemoteKey}
		if name == "" || name == k.RemoteKey {
			name = k.RemoteKey
		} else {
			entry["localKey"] = name
		}
		if seen[name] {
			return nil, fmt.Errorf("%q is used for two values", name)
		}
		seen[name] = true
		names = append(names, name)
		keys = append(keys, entry)
	}
	if err := validateSecretKeys(names); err != nil {
		return nil, err
	}
	if len(keys) > 0 {
		ref["keys"] = keys
	}
	return ref, nil
}

// externalSync describes how reading one environment's copy went.
func externalSync(o *unstructured.Unstructured, env string) gin.H {
	status, _, _ := unstructuredNestedMap(o.Object, "status")
	synced, _ := status["synced"].(bool)
	seen, _, _ := unstructured.NestedInt64(o.Object, "status", "observedGeneration")
	return gin.H{
		"environment":  env,
		"synced":       synced,
		"pending":      seen != o.GetGeneration() || getNestedString(status, "syncRequest") != o.GetAnnotations()[syncRequestAnnotation],
		"message":      getNestedString(status, "message"),
		"lastSyncedAt": getNestedString(status, "lastSyncedAt"),
	}
}

// revealedValues returns a VestaSecret's values. Those from a store are in no Vesta object,
// only in the Kubernetes Secret the operator wrote.
func (h *Handler) revealedValues(ctx context.Context, o *unstructured.Unstructured) (map[string]string, error) {
	spec, _, _ := unstructuredNestedMap(o.Object, "spec")
	if externalRef(spec) == nil {
		data, _, _ := unstructuredNestedMap(spec, "data")
		return stringMap(data), nil
	}
	values := map[string]string{}
	secret, err := h.K8s.Clientset.CoreV1().Secrets(o.GetNamespace()).Get(ctx, o.GetName(), metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return values, nil // not read yet
	}
	if err != nil {
		return nil, err
	}
	for k, v := range secret.Data {
		values[k] = string(v)
	}
	return values, nil
}

// SyncSharedSecret reads a shared secret's values from its store now.
func (h *Handler) SyncSharedSecret(c *gin.Context) {
	project, name := c.Param("projectId"), c.Param("name")
	list, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaSecretGVR, "",
		"kubernetes.getvesta.sh/project="+project+",kubernetes.getvesta.sh/shared=true")
	if err != nil {
		storeError(c, err)
		return
	}
	if refusedWith(c, h.checkSharedSecret(c, project, name, list.Items)) {
		return
	}
	var matching []unstructured.Unstructured
	for _, o := range list.Items {
		spec, _, _ := unstructuredNestedMap(o.Object, "spec")
		if o.GetName() == name && externalRef(spec) != nil {
			matching = append(matching, o)
		}
	}
	if h.requestSync(c.Request.Context(), matching) == 0 {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "no shared secret of this name comes from a secret store"})
		return
	}
	h.auditLog(c, "sync_shared_secret", "secret", name, name, project, "", nil)
	c.JSON(http.StatusAccepted, gin.H{"status": "syncing"})
}
