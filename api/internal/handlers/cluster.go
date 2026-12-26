package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/validation/path"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/yaml"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/rbac"
)

// ClusterUnlockHeader carries the id returned by UnlockCluster.
const ClusterUnlockHeader = "X-Vesta-Cluster-Unlock"

const (
	clusterUnlockTTL = 30 * time.Minute
	hiddenValue      = "<hidden>"
	lastApplied      = "kubectl.kubernetes.io/last-applied-configuration"
)

// clusterFail passes on what Kubernetes said, with its status: a conflict or a refusal by an
// admission webhook is something the person can act on.
func clusterFail(c *gin.Context, err error) {
	code := http.StatusBadGateway
	var status apierrors.APIStatus
	switch {
	case errors.Is(err, k8s.ErrClusterAccessDisabled):
		code = http.StatusNotFound
	case errors.As(err, &status) && status.Status().Code >= 400:
		code = int(status.Status().Code)
		// 401 would make the browser think the Vesta session had ended.
		if code == http.StatusUnauthorized {
			code = http.StatusBadGateway
		}
	}
	c.JSON(code, models.ErrorResponse{Code: code, Message: err.Error()})
}

// GetClusterAccess says whether cluster access is on, and how to turn it on.
func (h *Handler) GetClusterAccess(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"enabled":   h.Cluster.Enabled(),
		"terminal":  h.Cluster.Enabled() && h.Cluster.ServiceAccount != "",
		"namespace": ReleaseNamespace(),
		"release":   releaseName(),
	})
}

// ClusterAdmin lets through someone who is an admin now, not only when they signed in.
func (h *Handler) ClusterAdmin(c *gin.Context) {
	if !h.Cluster.Enabled() {
		clusterFail(c, k8s.ErrClusterAccessDisabled)
		c.Abort()
		return
	}
	user, err := h.DB.GetUserByID(c.Request.Context(), c.GetString("userId"))
	if err != nil || user.Role != rbac.RoleAdmin {
		c.AbortWithStatusJSON(http.StatusForbidden, models.ErrorResponse{Code: 403, Message: "cluster access is for instance admins"})
		return
	}
	c.Next()
}

// UnlockCluster exchanges a fresh proof of identity for a while of making changes.
func (h *Handler) UnlockCluster(c *gin.Context) {
	userID := c.GetString("userId")
	if !h.requireReauth(c, userID) {
		return
	}
	expiresAt := time.Now().Add(clusterUnlockTTL)
	id, err := h.DB.CreateClusterUnlock(c.Request.Context(), userID, expiresAt)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	h.auditLog(c, "cluster_unlock", "cluster", "", "", "", "", nil)
	c.JSON(http.StatusOK, gin.H{"unlockId": id, "expiresAt": expiresAt.Format(time.RFC3339)})
}

// requireClusterUnlock writes the response when the caller has not unlocked cluster access.
func (h *Handler) requireClusterUnlock(c *gin.Context) bool {
	if id := c.GetHeader(ClusterUnlockHeader); id != "" {
		ok, err := h.DB.ClusterUnlocked(c.Request.Context(), id, c.GetString("userId"))
		if err != nil {
			c.JSON(http.StatusServiceUnavailable, models.ErrorResponse{Code: 503, Message: "cannot check your confirmation, try again"})
			return false
		}
		if ok {
			return true
		}
	}
	c.JSON(http.StatusForbidden, models.ErrorResponse{Code: 403, Message: "confirm your identity first", Details: "cluster_locked"})
	return false
}

type clusterResource struct {
	Group      string   `json:"group"`
	Version    string   `json:"version"`
	Resource   string   `json:"resource"`
	Kind       string   `json:"kind"`
	Namespaced bool     `json:"namespaced"`
	Verbs      []string `json:"verbs"`
}

// ListClusterResources returns every listable type, custom ones included.
func (h *Handler) ListClusterResources(c *gin.Context) {
	client, err := h.Cluster.Client(c.Request.Context())
	if err != nil {
		clusterFail(c, err)
		return
	}
	// One broken aggregated API, such as a metrics server that is down, fails its own group
	// and leaves the rest usable.
	lists, err := client.Clientset.Discovery().ServerPreferredResources()
	if err != nil && len(lists) == 0 {
		clusterFail(c, err)
		return
	}
	out := []clusterResource{}
	for _, list := range lists {
		gv, err := schema.ParseGroupVersion(list.GroupVersion)
		if err != nil {
			continue
		}
		for _, r := range list.APIResources {
			for _, verb := range r.Verbs {
				if verb == "list" {
					out = append(out, clusterResource{gv.Group, gv.Version, r.Name, r.Kind, r.Namespaced, r.Verbs})
					break
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Group < out[j].Group
	})
	c.JSON(http.StatusOK, gin.H{"resources": out})
}

// clusterTarget reads which type, and which object of it, a request is about.
func clusterTarget(c *gin.Context) (gvr schema.GroupVersionResource, namespace, name string, ok bool) {
	gvr = schema.GroupVersionResource{Group: c.Query("group"), Version: c.Query("version"), Resource: c.Query("resource")}
	namespace, name = c.Query("namespace"), c.Query("name")
	ok = gvr.Version != "" && gvr.Resource != ""
	// These become parts of a URL sent with cluster-admin rights.
	for _, part := range []string{gvr.Group, gvr.Version, gvr.Resource, namespace, name} {
		ok = ok && len(path.IsValidPathSegmentName(part)) == 0
	}
	if !ok {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "a valid version and resource are required"})
	}
	return
}

type clusterRow struct {
	Name      string        `json:"name"`
	Namespace string        `json:"namespace,omitempty"`
	Cells     []interface{} `json:"cells"`
}

// ListClusterObjects lists one type with the columns kubectl shows, which the API server
// works out itself, for custom resources too.
func (h *Handler) ListClusterObjects(c *gin.Context) {
	gvr, namespace, _, ok := clusterTarget(c)
	if !ok {
		return
	}
	client, err := h.Cluster.Client(c.Request.Context())
	if err != nil {
		clusterFail(c, err)
		return
	}
	segments := []string{"/apis", gvr.Group, gvr.Version}
	if gvr.Group == "" {
		segments = []string{"/api", gvr.Version}
	}
	if namespace != "" {
		segments = append(segments, "namespaces", namespace)
	}
	limit := 500
	if n, err := strconv.Atoi(c.Query("limit")); err == nil && n > 0 && n < limit {
		limit = n
	}
	req := client.Clientset.Discovery().RESTClient().Get().AbsPath(append(segments, gvr.Resource)...).
		SetHeader("Accept", "application/json;as=Table;v=v1;g=meta.k8s.io,application/json").
		Param("limit", strconv.Itoa(limit))
	for _, p := range []string{"continue", "labelSelector", "fieldSelector"} {
		if v := c.Query(p); v != "" {
			req = req.Param(p, v)
		}
	}
	raw, err := req.Do(c.Request.Context()).Raw()
	if err != nil {
		// The raw client reports every refusal as "unknown"; the reason is in the body.
		var status metav1.Status
		if json.Unmarshal(raw, &status) == nil && status.Message != "" {
			err = &apierrors.StatusError{ErrStatus: status}
		}
		clusterFail(c, err)
		return
	}
	var table metav1.Table
	if err := json.Unmarshal(raw, &table); err != nil {
		clusterFail(c, err)
		return
	}
	if table.Kind != "Table" {
		clusterFail(c, errors.New("the cluster cannot list "+gvr.Resource+" as a table"))
		return
	}
	rows := make([]clusterRow, 0, len(table.Rows))
	for _, r := range table.Rows {
		// Only the name: annotations can repeat a Secret's contents.
		var meta struct {
			Metadata struct{ Name, Namespace string }
		}
		_ = json.Unmarshal(r.Object.Raw, &meta)
		rows = append(rows, clusterRow{meta.Metadata.Name, meta.Metadata.Namespace, r.Cells})
	}
	type column struct {
		Name string `json:"name"`
		// Wide columns are the ones kubectl shows only with -o wide.
		Wide bool `json:"wide"`
	}
	columns := make([]column, 0, len(table.ColumnDefinitions))
	for _, d := range table.ColumnDefinitions {
		columns = append(columns, column{d.Name, d.Priority > 0})
	}
	c.JSON(http.StatusOK, gin.H{"columns": columns, "rows": rows, "continue": table.Continue})
}

func clusterObjects(client *k8s.Client, gvr schema.GroupVersionResource, namespace string) dynamic.ResourceInterface {
	if namespace == "" {
		return client.Dynamic.Resource(gvr)
	}
	return client.Dynamic.Resource(gvr).Namespace(namespace)
}

func holdsSecrets(gvr schema.GroupVersionResource) bool {
	return (gvr.Group == "" && gvr.Resource == "secrets") ||
		(gvr.Group == k8s.VestaSecretGVR.Group && gvr.Resource == k8s.VestaSecretGVR.Resource)
}

// hideSecretValues keeps the keys, so the shape of the object is still clear.
func hideSecretValues(o *unstructured.Unstructured) {
	for _, at := range [][]string{{"data"}, {"stringData"}, {"spec", "data"}, {"spec", "stringData"}} {
		values, found, _ := unstructured.NestedMap(o.Object, at...)
		if !found {
			continue
		}
		for k := range values {
			values[k] = hiddenValue
		}
		_ = unstructured.SetNestedMap(o.Object, values, at...)
	}
	// kubectl apply leaves a copy of the whole object here.
	unstructured.RemoveNestedField(o.Object, "metadata", "annotations", lastApplied)
}

// GetClusterObject returns one object as YAML. Secret values need ?reveal=true and an unlock.
func (h *Handler) GetClusterObject(c *gin.Context) {
	gvr, namespace, name, ok := clusterTarget(c)
	if !ok {
		return
	}
	secret, reveal := holdsSecrets(gvr), c.Query("reveal") == "true"
	if secret && reveal && !h.requireClusterUnlock(c) {
		return
	}
	client, err := h.Cluster.Client(c.Request.Context())
	if err != nil {
		clusterFail(c, err)
		return
	}
	o, err := clusterObjects(client, gvr, namespace).Get(c.Request.Context(), name, metav1.GetOptions{})
	if err != nil {
		clusterFail(c, err)
		return
	}
	hidden := secret && !reveal
	if hidden {
		hideSecretValues(o)
	} else if secret {
		h.clusterAudit(c, "cluster_secret_reveal", gvr, namespace, name)
	}
	h.writeClusterObject(c, o, hidden)
}

func (h *Handler) writeClusterObject(c *gin.Context, o *unstructured.Unstructured, hidden bool) {
	uid := string(o.GetUID())
	o.SetManagedFields(nil)
	text, err := yaml.Marshal(o.Object)
	if err != nil {
		clusterFail(c, err)
		return
	}
	out := gin.H{"yaml": string(text), "hidden": hidden, "uid": uid}
	if containers, found, _ := unstructured.NestedSlice(o.Object, "spec", "containers"); found && o.GetKind() == "Pod" {
		names := []string{}
		for _, item := range containers {
			if m, ok := item.(map[string]interface{}); ok {
				names = append(names, getNestedString(m, "name"))
			}
		}
		out["containers"] = names
	}
	c.JSON(http.StatusOK, out)
}

// UpdateClusterObject replaces one object with edited YAML.
func (h *Handler) UpdateClusterObject(c *gin.Context) {
	gvr, namespace, name, ok := clusterTarget(c)
	if !ok || !h.requireClusterUnlock(c) {
		return
	}
	bad := func(message string) {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: message})
	}
	var req struct {
		YAML string `json:"yaml" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		bad(err.Error())
		return
	}
	o := &unstructured.Unstructured{}
	if err := yaml.Unmarshal([]byte(req.YAML), &o.Object); err != nil {
		bad("that is not valid YAML: " + err.Error())
		return
	}
	switch {
	case o.GetKind() == "" || o.GetAPIVersion() == "":
		bad("apiVersion and kind are required")
		return
	case o.GetName() != name || o.GetNamespace() != namespace:
		bad("the name and namespace cannot be changed")
		return
	case o.GetResourceVersion() == "":
		// Without it the update would overwrite whatever changed in the meantime.
		bad("metadata.resourceVersion is missing; reload the object and edit it again")
		return
	}
	if holdsSecrets(gvr) {
		for _, at := range [][]string{{"data"}, {"stringData"}, {"spec", "data"}, {"spec", "stringData"}} {
			values, _, _ := unstructured.NestedMap(o.Object, at...)
			for _, v := range values {
				if v == hiddenValue {
					bad("reveal the values before editing, or they would be replaced by " + hiddenValue)
					return
				}
			}
		}
	}
	client, err := h.Cluster.Client(c.Request.Context())
	if err != nil {
		clusterFail(c, err)
		return
	}
	updated, err := clusterObjects(client, gvr, namespace).Update(c.Request.Context(), o, metav1.UpdateOptions{FieldManager: "vesta-cluster-access"})
	if err != nil {
		clusterFail(c, err)
		return
	}
	h.clusterAudit(c, "cluster_object_update", gvr, namespace, name)
	h.writeClusterObject(c, updated, false)
}

// DeleteClusterObject deletes one object. The uid makes sure it is still the one that was on
// screen, not a new object that took its name.
func (h *Handler) DeleteClusterObject(c *gin.Context) {
	gvr, namespace, name, ok := clusterTarget(c)
	if !ok || !h.requireClusterUnlock(c) {
		return
	}
	// An empty name would address the whole collection.
	if name == "" {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "a name is required"})
		return
	}
	client, err := h.Cluster.Client(c.Request.Context())
	if err != nil {
		clusterFail(c, err)
		return
	}
	background := metav1.DeletePropagationBackground
	opts := metav1.DeleteOptions{PropagationPolicy: &background}
	if uid := c.Query("uid"); uid != "" {
		opts.Preconditions = metav1.NewUIDPreconditions(uid)
	}
	if err := clusterObjects(client, gvr, namespace).Delete(c.Request.Context(), name, opts); err != nil {
		clusterFail(c, err)
		return
	}
	h.clusterAudit(c, "cluster_object_delete", gvr, namespace, name)
	c.Status(http.StatusNoContent)
}

// GetClusterPodLogs returns the end of any pod's log.
func (h *Handler) GetClusterPodLogs(c *gin.Context) {
	client, err := h.Cluster.Client(c.Request.Context())
	if err != nil {
		clusterFail(c, err)
		return
	}
	tail := int64(500)
	if n, err := strconv.ParseInt(c.Query("tail"), 10, 64); err == nil && n > 0 && n <= 5000 {
		tail = n
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	logs, err := client.GetPodLogs(ctx, c.Query("namespace"), c.Query("name"), c.Query("container"), tail, c.Query("previous") == "true")
	if err != nil {
		clusterFail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"logs": logs})
}

func (h *Handler) clusterAudit(c *gin.Context, action string, gvr schema.GroupVersionResource, namespace, name string) {
	h.auditLog(c, action, gvr.GroupResource().String(), "", name, "", "", map[string]interface{}{"namespace": namespace})
}
