package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/middleware"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/rbac"
	"kubernetes.getvesta.sh/api/internal/registry"
)

const externalReadOnly = "these values come from a secret store; change them there"

// restartDeployment patches a deployment to trigger a rolling restart after config changes.
func (h *Handler) restartDeployment(c *gin.Context, namespace, deployName string) {
	now := time.Now().Format(time.RFC3339)
	patch := map[string]interface{}{
		"spec": map[string]interface{}{
			"template": map[string]interface{}{
				"metadata": map[string]interface{}{
					"annotations": map[string]interface{}{
						"kubernetes.getvesta.sh/restartedAt": now,
					},
				},
			},
		},
	}
	patchBytes, _ := json.Marshal(patch)
	h.K8s.PatchResource(c.Request.Context(), k8s.DeploymentGVR, namespace, deployName, patchBytes)
}

func (h *Handler) CreateAppEnvSecret(c *gin.Context) {
	appID := c.Param("appId")
	env := c.Param("env")

	var req models.CreateSecretRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	if req.Type == "" {
		req.Type = "Opaque"
	}

	if err := validateSecretDataKeys(req.Data); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	app, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, appID)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "app not found"})
		return
	}
	appSpec, _, _ := unstructuredNestedMap(app.Object, "spec")
	project := getNestedString(appSpec, "project")
	namespace := fmt.Sprintf("%s-%s", project, env)
	secretName := fmt.Sprintf("%s-secrets", appID)

	// Try to get existing secret and merge keys
	existing, _ := h.K8s.GetResource(c.Request.Context(), k8s.VestaSecretGVR, namespace, secretName)
	if existing != nil {
		// Merge new keys into existing data
		existingSpec, _, _ := unstructuredNestedMap(existing.Object, "spec")
		if externalRef(existingSpec) != nil {
			c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409, Message: externalReadOnly})
			return
		}
		existingData, _, _ := unstructuredNestedMap(existingSpec, "data")
		if existingData == nil {
			existingData = make(map[string]interface{})
		}
		for k, v := range req.Data {
			existingData[k] = v
		}
		existingSpec["data"] = existingData
		existing.Object["spec"] = existingSpec
		_, err = h.K8s.UpdateResource(c.Request.Context(), k8s.VestaSecretGVR, namespace, existing)
	} else {
		// Create new secret
		spec := map[string]interface{}{
			"type":        req.Type,
			"project":     project,
			"app":         appID,
			"environment": env,
		}
		if req.Data != nil {
			data := make(map[string]interface{}, len(req.Data))
			for k, v := range req.Data {
				data[k] = v
			}
			spec["data"] = data
		}

		obj := map[string]interface{}{
			"apiVersion": "kubernetes.getvesta.sh/v1alpha1",
			"kind":       "VestaSecret",
			"metadata": map[string]interface{}{
				"name":      secretName,
				"namespace": namespace,
				"labels": map[string]interface{}{
					"kubernetes.getvesta.sh/project":     project,
					"kubernetes.getvesta.sh/app":         appID,
					"kubernetes.getvesta.sh/environment": env,
				},
			},
			"spec": spec,
		}
		_, err = h.K8s.CreateResource(c.Request.Context(), k8s.VestaSecretGVR, namespace, obj)
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	keys := make([]string, 0)
	if req.Data != nil {
		for k := range req.Data {
			keys = append(keys, k)
		}
	}

	c.JSON(http.StatusCreated, gin.H{
		"name":        secretName,
		"namespace":   namespace,
		"app":         appID,
		"environment": env,
		"type":        req.Type,
		"keys":        keys,
	})

	h.restartDeployment(c, namespace, appID)

	h.auditLog(c, "create_secret", "secret", secretName, secretName, project, env,
		map[string]interface{}{"app": appID, "keyCount": len(keys)})
}

func (h *Handler) DeleteAppEnvSecretKey(c *gin.Context) {
	appID := c.Param("appId")
	env := c.Param("env")
	key := c.Param("key")

	app, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, appID)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "app not found"})
		return
	}
	appSpec, _, _ := unstructuredNestedMap(app.Object, "spec")
	project := getNestedString(appSpec, "project")
	namespace := fmt.Sprintf("%s-%s", project, env)

	secretName := fmt.Sprintf("%s-secrets", appID)
	existing, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaSecretGVR, namespace, secretName)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "no secrets found"})
		return
	}

	spec, _, _ := unstructuredNestedMap(existing.Object, "spec")
	data, _, _ := unstructuredNestedMap(spec, "data")
	if data == nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "key not found"})
		return
	}

	delete(data, key)
	spec["data"] = data
	existing.Object["spec"] = spec

	if _, err := h.K8s.UpdateResource(c.Request.Context(), k8s.VestaSecretGVR, namespace, existing); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	h.restartDeployment(c, namespace, appID)

	c.Status(http.StatusNoContent)
}

func (h *Handler) ListAppEnvSecrets(c *gin.Context) {
	appID := c.Param("appId")
	env := c.Param("env")

	app, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, appID)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "app not found"})
		return
	}
	appSpec, _, _ := unstructuredNestedMap(app.Object, "spec")
	project := getNestedString(appSpec, "project")
	namespace := fmt.Sprintf("%s-%s", project, env)

	// One secret per app/env named "{appID}-secrets"
	secretName := fmt.Sprintf("%s-secrets", appID)
	secret, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaSecretGVR, namespace, secretName)
	if err != nil {
		// No secret exists yet
		c.JSON(http.StatusOK, models.ListResponse{Items: []map[string]interface{}{}, Total: 0})
		return
	}

	spec, _, _ := unstructuredNestedMap(secret.Object, "spec")
	keys := extractSecretKeys(spec)

	items := []map[string]interface{}{
		{
			"name":        secretName,
			"namespace":   namespace,
			"type":        getNestedString(spec, "type"),
			"keys":        keys,
			"app":         appID,
			"environment": env,
		},
	}

	c.JSON(http.StatusOK, models.ListResponse{Items: items, Total: 1})
}

// RevealAppEnvSecretValues reveals values for an app/environment secret.
// Accessible by global admins and project owners.
func (h *Handler) RevealAppEnvSecretValues(c *gin.Context) {
	appID := c.Param("appId")
	env := c.Param("env")

	app, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, appID)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "app not found"})
		return
	}

	appSpec, _, _ := unstructuredNestedMap(app.Object, "spec")
	project := getNestedString(appSpec, "project")

	// Admins always pass; project owners may also reveal secrets in their project
	userRole, _ := c.Get("role")
	if userRole != "admin" {
		userID := c.GetString("userId")
		ok, err := h.DB.IsProjectOwner(c.Request.Context(), project, userID)
		if err != nil || !ok {
			c.JSON(http.StatusForbidden, models.ErrorResponse{Code: 403, Message: "insufficient permissions"})
			return
		}
	}

	namespace := fmt.Sprintf("%s-%s", project, env)
	secretName := fmt.Sprintf("%s-secrets", appID)

	secret, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaSecretGVR, namespace, secretName)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "secret not found"})
		return
	}

	spec, _, _ := unstructuredNestedMap(secret.Object, "spec")
	keys := extractSecretKeys(spec)
	values := make(map[string]string)
	if data, ok := spec["data"].(map[string]interface{}); ok {
		for k, v := range data {
			if s, ok := v.(string); ok {
				values[k] = s
			}
		}
	}

	h.auditLog(c, "reveal_secret", "secret", secretName, secretName, project, env,
		map[string]interface{}{
			"app":       appID,
			"keys":      keys,
			"namespace": namespace,
		})

	c.JSON(http.StatusOK, gin.H{
		"id":          secretName,
		"name":        secretName,
		"namespace":   namespace,
		"type":        getNestedString(spec, "type"),
		"project":     project,
		"app":         appID,
		"environment": env,
		"values":      values,
	})
}

func (h *Handler) ListSecrets(c *gin.Context) {
	project := c.Query("project")
	labelSelector := ""
	if project != "" {
		labelSelector = "kubernetes.getvesta.sh/project=" + project
	}

	list, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaSecretGVR, "", labelSelector)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	access := h.newSecretAccess(c)
	items := make([]map[string]interface{}, 0, len(list.Items))
	for _, item := range list.Items {
		// Left out rather than redacted: names and keys say enough about a project.
		if !access.may(&item, rbac.ActionRead) {
			continue
		}
		spec, _, _ := unstructuredNestedMap(item.Object, "spec")
		labels := item.GetLabels()
		keys := secretKeyNames(&item)
		items = append(items, map[string]interface{}{
			"id":          item.GetName(),
			"name":        item.GetName(),
			"namespace":   item.GetNamespace(),
			"type":        getNestedString(spec, "type"),
			"keys":        keys,
			"project":     labels["kubernetes.getvesta.sh/project"],
			"app":         labels["kubernetes.getvesta.sh/app"],
			"environment": labels["kubernetes.getvesta.sh/environment"],
			"createdAt":   item.GetCreationTimestamp().Format("2006-01-02T15:04:05Z"),
		})
	}

	c.JSON(http.StatusOK, models.ListResponse{Items: items, Total: len(items)})
}

func (h *Handler) UpdateSecret(c *gin.Context) {
	secretID := c.Param("secretId")
	existing, ok := h.addressedSecret(c, secretID)
	if !ok {
		return
	}
	namespace := existing.GetNamespace()

	var patch map[string]interface{}
	if err := c.ShouldBindJSON(&patch); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	spec, _, _ := unstructuredNestedMap(existing.Object, "spec")
	if externalRef(spec) != nil {
		c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409, Message: externalReadOnly})
		return
	}
	if data, ok := patch["data"].(map[string]interface{}); ok {
		if err := validateSecretDataKeysAny(data); err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
			return
		}
		spec["data"] = data
	}
	existing.Object["spec"] = spec

	if _, err := h.K8s.UpdateResource(c.Request.Context(), k8s.VestaSecretGVR, namespace, existing); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	// Restart deployment — secretID is typically "{appId}-secrets"
	appID := getNestedString(spec, "app")
	if appID != "" {
		h.restartDeployment(c, namespace, appID)
	}

	c.JSON(http.StatusOK, gin.H{"id": secretID, "message": "secret updated"})
}

func (h *Handler) DeleteSecret(c *gin.Context) {
	secret, ok := h.addressedSecret(c, c.Param("secretId"))
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if err := h.K8s.DeleteResource(ctx, k8s.VestaSecretGVR, secret.GetNamespace(), secret.GetName()); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	if isRegistrySecret(secret) {
		// And the stored password, or a deleted credential leaves a live secret behind.
		h.deleteRegistryPassword(ctx, secret.GetName())
	}
	c.Status(http.StatusNoContent)
}

func (h *Handler) CreateRegistrySecret(c *gin.Context) {
	var req struct {
		Name     string `json:"name" binding:"required"`
		Registry string `json:"registry" binding:"required"`
		Username string `json:"username" binding:"required"`
		Password string `json:"password" binding:"required"`
		Flavor   string `json:"flavor"`
		// Scope and Project decide who may use this credential afterwards. Empty Scope
		// takes the platform default, which is global unless the instance changed it.
		Scope   string `json:"scope"`
		Project string `json:"project"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	// Normalised before it is stored, because the operator uses this value verbatim as the
	// key of the docker config "auths" map and kubelet looks that key up by the host of the
	// image being pulled. Stored as typed, "https://harbor.example.com:443" never matches
	// an image at "harbor.example.com/lib/app", and the only symptom is ImagePullBackOff --
	// which points at the image rather than at the credential.
	//
	// Credentials stored before this are left alone: rewriting one could break an install
	// that happens to work. The test endpoint reports the mismatch instead.
	if req.Flavor == registry.FlavorECR {
		// Checked before anything is written: a malformed ECR credential would otherwise
		// be stored and fail only when the operator first tries to trade it for a login.
		if err := registry.ValidateECRCredential(req.Registry, req.Username); err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
			return
		}
	}
	authsKey, _ := registry.NormalizeRegistry(req.Registry)

	// The password goes into a Kubernetes Secret and the credential only references it.
	// Written first: a failure here means no credential is created at all, which is better
	// than one that exists and cannot authenticate.
	passwordRef, err := h.writeRegistryPassword(c.Request.Context(), req.Name, req.Password)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	dockerConfig := map[string]interface{}{
		"registry":          authsKey,
		"username":          req.Username,
		"passwordSecretRef": passwordRef,
	}
	if req.Flavor != "" {
		dockerConfig["flavor"] = req.Flavor
	}

	scope := ResolveSecretScope(req.Scope, h.defaultSecretScope(c))

	if scope == SecretScopeGlobal && c.GetString("role") != rbac.RoleAdmin {
		// A global credential is usable by everyone who can reach this page, so creating one
		// is an instance-wide act. Letting any developer make one would mean scoping could
		// always be sidestepped by choosing the weaker option.
		//
		// The message names the way forward, because on an instance whose default is global
		// this is the path a developer lands on without having chosen anything.
		c.JSON(http.StatusForbidden, models.ErrorResponse{
			Code: 403,
			Message: "only an administrator can create an instance-wide registry credential; " +
				"scope it to a project instead, or ask an administrator",
		})
		return
	}

	spec := map[string]interface{}{
		"type":         "kubernetes.io/dockerconfigjson",
		"dockerConfig": dockerConfig,
		"scope":        scope,
	}

	if scope == SecretScopeProject {
		// A project-scoped credential naming no project can never be accessed by anyone --
		// there is no membership to check against, so the access check fails closed. That
		// is the correct behaviour at read time and a useless object to have created, so
		// it is refused here instead.
		if req.Project == "" {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{
				Code:    400,
				Message: "a project-scoped credential must name a project",
			})
			return
		}
		// And the caller has to be able to put a credential in that project, or scoping
		// would be a way to hand secrets to a project you have no part in.
		if !rbac.Can(middleware.EffectiveRoleFor(c, h.DB, req.Project, ""), rbac.ActionSecrets) {
			c.JSON(http.StatusForbidden, models.ErrorResponse{
				Code:    403,
				Message: "you do not have permission to add secrets to that project",
			})
			return
		}
		spec["project"] = req.Project
	}

	obj := map[string]interface{}{
		"apiVersion": "kubernetes.getvesta.sh/v1alpha1",
		"kind":       "VestaSecret",
		"metadata": map[string]interface{}{
			"name":      req.Name,
			"namespace": vestaSystemNS,
			"labels": map[string]interface{}{
				"kubernetes.getvesta.sh/type": "registry",
			},
		},
		"spec": spec,
	}

	result, err := h.K8s.CreateResource(c.Request.Context(), k8s.VestaSecretGVR, vestaSystemNS, obj)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"id":   result.GetName(),
		"name": result.GetName(),
		// The normalised form, so the UI shows what was actually stored rather than what
		// was typed.
		"registry":  authsKey,
		"username":  req.Username,
		"type":      "kubernetes.io/dockerconfigjson",
		"createdAt": result.GetCreationTimestamp().Format("2006-01-02T15:04:05Z"),
	})
}

func (h *Handler) ListRegistrySecrets(c *gin.Context) {
	list, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaSecretGVR, vestaSystemNS,
		"kubernetes.getvesta.sh/type=registry")
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	items := make([]map[string]interface{}, 0, len(list.Items))
	for _, item := range list.Items {
		spec, _, _ := unstructuredNestedMap(item.Object, "spec")

		// A project-scoped credential belongs to its project's members. Filtered out rather
		// than redacted: the name and registry host are themselves worth not leaking, and a
		// redacted row invites a support ticket about a credential the caller cannot use.
		if !h.mayAccessSecret(c, spec, rbac.ActionRead) {
			continue
		}

		scope, project := h.secretScopeOf(c, spec)
		dc, _, _ := unstructuredNestedMap(spec, "dockerConfig")
		status, _, _ := unstructuredNestedMap(item.Object, "status")
		entry := map[string]interface{}{
			"id":        item.GetName(),
			"name":      item.GetName(),
			"registry":  getNestedString(dc, "registry"),
			"username":  getNestedString(dc, "username"),
			"flavor":    getNestedString(dc, "flavor"),
			"scope":     scope,
			"project":   project,
			"createdAt": item.GetCreationTimestamp().Format("2006-01-02T15:04:05Z"),
		}
		// For credentials whose registry login is short-lived (ECR): when the current one
		// expires, and whether the operator managed to obtain it.
		if exp := getNestedString(status, "tokenExpiresAt"); exp != "" {
			entry["tokenExpiresAt"] = exp
		}
		if synced, ok := status["synced"].(bool); ok {
			entry["synced"] = synced
		}
		items = append(items, entry)
	}

	c.JSON(http.StatusOK, models.ListResponse{Items: items, Total: len(items)})
}

func (h *Handler) DeleteRegistrySecret(c *gin.Context) {
	name := c.Param("name")

	// Read before deleting. Removing a credential an app pulls with breaks that app's next
	// deploy, so a caller who may not even see the credential must not be able to delete it
	// by guessing its name.
	obj, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaSecretGVR, vestaSystemNS, name)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "registry secret not found"})
		return
	}
	spec, _, _ := unstructuredNestedMap(obj.Object, "spec")
	if !h.mayAccessSecret(c, spec, rbac.ActionSecrets) {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "registry secret not found"})
		return
	}

	if err := h.K8s.DeleteResource(c.Request.Context(), k8s.VestaSecretGVR, vestaSystemNS, name); err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "registry secret not found"})
		return
	}

	// And the stored password, or a deleted credential leaves a live secret behind.
	h.deleteRegistryPassword(c.Request.Context(), name)

	c.Status(http.StatusNoContent)
}

func extractSecretKeys(spec map[string]interface{}) []string {
	keys := make([]string, 0)
	if data, ok := spec["data"].(map[string]interface{}); ok {
		for k := range data {
			keys = append(keys, k)
		}
	}
	return keys
}

// secretKeyNames lists a secret's keys. For values from a store, those are known only once
// the operator has read them.
func secretKeyNames(o *unstructured.Unstructured) []string {
	spec, _, _ := unstructuredNestedMap(o.Object, "spec")
	if externalRef(spec) == nil {
		return extractSecretKeys(spec)
	}
	keys, _, _ := unstructured.NestedStringSlice(o.Object, "status", "keys")
	if keys == nil {
		keys = []string{}
	}
	return keys
}

// RevealSecretValues returns actual secret values.
// Accessible by global admins and project owners.
func (h *Handler) RevealSecretValues(c *gin.Context) {
	secretID := c.Param("secretId")
	secret, ok := h.addressedSecret(c, secretID)
	if !ok {
		return
	}
	namespace := secret.GetNamespace()

	spec, _, _ := unstructuredNestedMap(secret.Object, "spec")
	labels := secret.GetLabels()
	keys := secretKeyNames(secret)

	// Admins always pass; project owners may also reveal secrets in their project
	userRole, _ := c.Get("role")
	if userRole != "admin" {
		project := labels["kubernetes.getvesta.sh/project"]
		userID := c.GetString("userId")
		ok, err := h.DB.IsProjectOwner(c.Request.Context(), project, userID)
		if err != nil || !ok {
			c.JSON(http.StatusForbidden, models.ErrorResponse{Code: 403, Message: "insufficient permissions"})
			return
		}
	}

	values, err := h.revealedValues(c.Request.Context(), secret)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	project := labels["kubernetes.getvesta.sh/project"]
	app := labels["kubernetes.getvesta.sh/app"]
	env := labels["kubernetes.getvesta.sh/environment"]

	h.auditLog(c, "reveal_secret", "secret", secretID, secretID, project, env,
		map[string]interface{}{
			"app":       app,
			"keys":      keys,
			"namespace": namespace,
		})

	c.JSON(http.StatusOK, gin.H{
		"id":          secretID,
		"name":        secretID,
		"namespace":   namespace,
		"type":        getNestedString(spec, "type"),
		"project":     project,
		"app":         app,
		"environment": env,
		"values":      values,
	})
}

// ─── Shared Secrets ──────────────────────────────────────────────────────────

// UpdateSharedSecret updates data on an existing shared secret across all its environments.
func (h *Handler) UpdateSharedSecret(c *gin.Context) {
	projectID := c.Param("projectId")
	name := c.Param("name")

	var req struct {
		Data       map[string]string `json:"data"`
		DeleteKeys []string          `json:"deleteKeys,omitempty"`
		// External changes where a secret from a store is read.
		External *externalSource `json:"external,omitempty"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	if req.External != nil && len(req.Data)+len(req.DeleteKeys) > 0 {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "give either values or a secret store, not both"})
		return
	}
	var external map[string]interface{}
	if req.External != nil {
		var err error
		if external, err = req.External.resolve(c.Request.Context(), h, projectID); err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
			return
		}
	} else if len(req.Data) == 0 && len(req.DeleteKeys) == 0 {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "data or deleteKeys required"})
		return
	}

	if err := validateSecretDataKeys(req.Data); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	list, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaSecretGVR, "",
		"kubernetes.getvesta.sh/project="+projectID+",kubernetes.getvesta.sh/shared=true")
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	if refusedWith(c, h.checkSharedSecret(c, projectID, name, list.Items)) {
		return
	}

	updated := 0
	for _, item := range list.Items {
		if item.GetName() != name {
			continue
		}
		spec, _, _ := unstructuredNestedMap(item.Object, "spec")
		if (externalRef(spec) != nil) != (external != nil) {
			message := externalReadOnly
			if external != nil {
				message = "Vesta holds the values of this secret. Create a new one from the secret store, and bind it in this one's place."
			}
			c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409, Message: message})
			return
		}
		if external != nil {
			spec["externalSecret"] = external
		} else {
			existingData, _, _ := unstructuredNestedMap(spec, "data")
			if existingData == nil {
				existingData = make(map[string]interface{})
			}
			for k, v := range req.Data {
				existingData[k] = v
			}
			for _, k := range req.DeleteKeys {
				delete(existingData, k)
			}
			spec["data"] = existingData
		}
		item.Object["spec"] = spec
		if _, err := h.K8s.UpdateResource(c.Request.Context(), k8s.VestaSecretGVR, item.GetNamespace(), &item); err == nil {
			updated++
		}
	}

	if updated == 0 {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "shared secret not found"})
		return
	}

	keys := make([]string, 0, len(req.Data))
	for k := range req.Data {
		keys = append(keys, k)
	}

	h.auditLog(c, "update_shared_secret", "secret", name, name, projectID, "",
		map[string]interface{}{"updatedKeys": keys, "deletedKeys": req.DeleteKeys, "external": external})

	c.JSON(http.StatusOK, gin.H{"name": name, "message": "shared secret updated", "updatedEnvironments": updated})
}

// RevealSharedSecret reveals values of a shared secret. Admin-only, audit-logged.
func (h *Handler) RevealSharedSecret(c *gin.Context) {
	projectID := c.Param("projectId")
	name := c.Param("name")

	list, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaSecretGVR, "",
		"kubernetes.getvesta.sh/project="+projectID+",kubernetes.getvesta.sh/shared=true")
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	// Values Vesta holds are the same in every environment, so any copy will do. Values from
	// a store can differ, so the caller may say which one.
	// Only from an environment whose secrets they may see, though: the copies are separate
	// objects, and one can have been given values of its own.
	environment := c.Query("environment")
	hidden := ""
	for _, item := range list.Items {
		if item.GetName() != name || (environment != "" && item.GetNamespace() != projectID+"-"+environment) {
			continue
		}
		if env := strings.TrimPrefix(item.GetNamespace(), projectID+"-"); !h.roleAllowsIn(c, projectID, env, rbac.ActionSecrets) {
			hidden = env
			continue
		}
		values, err := h.revealedValues(c.Request.Context(), &item)
		if err != nil {
			c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
			return
		}

		h.auditLog(c, "reveal_secret", "secret", name, name, projectID, "",
			map[string]interface{}{
				"shared":    true,
				"keys":      secretKeyNames(&item),
				"namespace": item.GetNamespace(),
			})

		c.JSON(http.StatusOK, gin.H{
			"id":     name,
			"name":   name,
			"values": values,
		})
		return
	}

	if hidden != "" {
		c.JSON(http.StatusForbidden, models.ErrorResponse{Code: 403, Message: environmentRefusal(projectID, hidden, rbac.ActionSecrets)})
		return
	}
	c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "shared secret not found"})
}

func (h *Handler) CreateSharedSecret(c *gin.Context) {
	projectID := c.Param("projectId")

	var req struct {
		Name         string            `json:"name" binding:"required"`
		Data         map[string]string `json:"data"`
		Environments []string          `json:"environments,omitempty"`
		// External takes the values from a secret store instead of from Data.
		External *externalSource `json:"external,omitempty"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	if (req.Data == nil) == (req.External == nil) {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "give either values or a secret store to read them from"})
		return
	}
	var external map[string]interface{}
	if req.External != nil {
		var err error
		if external, err = req.External.resolve(c.Request.Context(), h, projectID); err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
			return
		}
	}

	if err := validateSecretDataKeys(req.Data); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	project, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaProjectGVR, vestaSystemNS, projectID)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "project not found"})
		return
	}
	projectSpec, _, _ := unstructuredNestedMap(project.Object, "spec")
	known := specEnvironmentNames(projectSpec)
	if len(known) == 0 {
		known = []string{"default"}
	}
	environments := req.Environments
	if len(environments) == 0 {
		environments = known
	}
	for _, env := range environments {
		if !slices.Contains(known, env) {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: fmt.Sprintf("project has no environment %q", env)})
			return
		}
	}

	if refusedWith(c, h.checkEnvironments(c, projectID, environments, rbac.ActionSecrets)) {
		return
	}

	data := make(map[string]interface{}, len(req.Data))
	for k, v := range req.Data {
		data[k] = v
	}

	// Checked before anything is written. Turning one kind into the other in place would
	// either discard values Vesta holds or cut a secret off from its store.
	for _, env := range environments {
		existing, _ := h.K8s.GetResource(c.Request.Context(), k8s.VestaSecretGVR, fmt.Sprintf("%s-%s", projectID, env), req.Name)
		if existing == nil {
			continue
		}
		existingSpec, _, _ := unstructuredNestedMap(existing.Object, "spec")
		if external != nil || externalRef(existingSpec) != nil {
			c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409, Message: fmt.Sprintf("a secret called %q already exists in %s; use another name", req.Name, env)})
			return
		}
	}

	var failed []string
	for _, env := range environments {
		namespace := fmt.Sprintf("%s-%s", projectID, env)
		// An environment may have no namespace until something is put in it.
		if err := h.K8s.EnsureNamespace(c.Request.Context(), namespace); err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", env, err))
			continue
		}
		secretSpec := map[string]interface{}{"type": "Opaque", "project": projectID}
		if external != nil {
			secretSpec["externalSecret"] = external
		} else {
			secretSpec["data"] = data
		}
		obj := map[string]interface{}{
			"apiVersion": "kubernetes.getvesta.sh/v1alpha1",
			"kind":       "VestaSecret",
			"metadata": map[string]interface{}{
				"name":      req.Name,
				"namespace": namespace,
				"labels": map[string]interface{}{
					"kubernetes.getvesta.sh/project": projectID,
					"kubernetes.getvesta.sh/shared":  "true",
				},
			},
			"spec": secretSpec,
		}

		existing, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaSecretGVR, namespace, req.Name)
		if existing != nil {
			existingSpec, _, _ := unstructuredNestedMap(existing.Object, "spec")
			existingSpec["data"] = data
			existing.Object["spec"] = existingSpec
			_, err = h.K8s.UpdateResource(c.Request.Context(), k8s.VestaSecretGVR, namespace, existing)
		} else {
			_, err = h.K8s.CreateResource(c.Request.Context(), k8s.VestaSecretGVR, namespace, obj)
		}
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", env, err))
		}
	}

	if len(failed) > 0 {
		// Every failure, not the last result: one environment succeeding after another
		// failed used to look like success.
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "not created in " + strings.Join(failed, "; ")})
		return
	}

	keys := make([]string, 0, len(req.Data))
	for k := range req.Data {
		keys = append(keys, k)
	}

	c.JSON(http.StatusCreated, gin.H{
		"name":         req.Name,
		"project":      projectID,
		"keys":         keys,
		"environments": environments,
		"shared":       true,
		"external":     external,
	})

	h.auditLog(c, "create_shared_secret", "secret", req.Name, req.Name, projectID, "",
		map[string]interface{}{"keys": keys, "environments": environments, "external": external})
}

func (h *Handler) ListSharedSecrets(c *gin.Context) {
	projectID := c.Param("projectId")

	list, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaSecretGVR, "",
		"kubernetes.getvesta.sh/project="+projectID+",kubernetes.getvesta.sh/shared=true")
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	// Group by name, collect environments
	type sharedEntry struct {
		Name         string   `json:"name"`
		Keys         []string `json:"keys"`
		Environments []string `json:"environments"`
		CreatedAt    string   `json:"createdAt"`
		// External and Sync are set for values read from a secret store.
		External map[string]interface{} `json:"external,omitempty"`
		Sync     []gin.H                `json:"sync,omitempty"`
	}
	grouped := map[string]*sharedEntry{}
	for _, item := range list.Items {
		name := item.GetName()
		spec, _, _ := unstructuredNestedMap(item.Object, "spec")
		labels := item.GetLabels()
		env := labels["kubernetes.getvesta.sh/environment"]
		if env == "" {
			// Derive env from namespace: {project}-{env}
			ns := item.GetNamespace()
			prefix := projectID + "-"
			if len(ns) > len(prefix) {
				env = ns[len(prefix):]
			}
		}

		if _, ok := grouped[name]; !ok {
			grouped[name] = &sharedEntry{
				Name:      name,
				Keys:      secretKeyNames(&item),
				CreatedAt: item.GetCreationTimestamp().Format("2006-01-02T15:04:05Z"),
				External:  externalRef(spec),
			}
		}
		if externalRef(spec) != nil {
			grouped[name].Sync = append(grouped[name].Sync, externalSync(&item, env))
			// One environment may have been read while another could not be.
			for _, k := range secretKeyNames(&item) {
				if !slices.Contains(grouped[name].Keys, k) {
					grouped[name].Keys = append(grouped[name].Keys, k)
				}
			}
		}
		if env != "" {
			grouped[name].Environments = append(grouped[name].Environments, env)
		}
	}

	items := make([]sharedEntry, 0, len(grouped))
	for _, name := range sortedKeys(grouped) {
		items = append(items, *grouped[name])
	}

	c.JSON(http.StatusOK, models.ListResponse{Items: items, Total: len(items)})
}

func (h *Handler) DeleteSharedSecret(c *gin.Context) {
	projectID := c.Param("projectId")
	name := c.Param("name")

	list, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaSecretGVR, "",
		"kubernetes.getvesta.sh/project="+projectID+",kubernetes.getvesta.sh/shared=true")
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	if refusedWith(c, h.checkSharedSecret(c, projectID, name, list.Items)) {
		return
	}

	deleted := 0
	for _, item := range list.Items {
		if item.GetName() == name {
			if err := h.K8s.DeleteResource(c.Request.Context(), k8s.VestaSecretGVR, item.GetNamespace(), name); err == nil {
				deleted++
			}
		}
	}

	if deleted == 0 {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "shared secret not found"})
		return
	}

	h.auditLog(c, "delete_shared_secret", "secret", name, name, projectID, "", nil)
	c.Status(http.StatusNoContent)
}

// ─── Bind / Unbind Shared Secrets ────────────────────────────────────────────

func (h *Handler) BindSharedSecret(c *gin.Context) {
	appID := c.Param("appId")

	var req struct {
		Name        string `json:"name" binding:"required"`
		Environment string `json:"environment" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	existing, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, appID)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "app not found"})
		return
	}

	spec, _, _ := unstructuredNestedMap(existing.Object, "spec")
	runtime, _, _ := unstructuredNestedMap(spec, "runtime")
	if runtime == nil {
		runtime = map[string]interface{}{}
	}

	if h.refusedIn(c, getNestedString(spec, "project"), req.Environment, rbac.ActionSecrets) {
		return
	}

	secrets, _ := runtime["secrets"].([]interface{})

	// Check if already bound for this environment
	for _, s := range secrets {
		if sm, ok := s.(map[string]interface{}); ok {
			if ref, ok := sm["secretRef"].(map[string]interface{}); ok {
				if ref["name"] == req.Name {
					envs, _ := sm["environments"].([]interface{})
					if len(envs) == 0 {
						// No list means all of them. Starting one would take the secret away
						// from every other environment.
						c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409, Message: "shared secret already bound to every environment"})
						return
					}
					for _, e := range envs {
						if e == req.Environment {
							c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409, Message: "shared secret already bound to this environment"})
							return
						}
					}
					// Same secret exists but for other environments — add this env
					envs = append(envs, req.Environment)
					sm["environments"] = envs
					runtime["secrets"] = secrets
					spec["runtime"] = runtime
					existing.Object["spec"] = spec
					if _, err := h.K8s.UpdateResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, existing); err != nil {
						c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
						return
					}
					c.JSON(http.StatusOK, gin.H{"message": "shared secret bound", "name": req.Name, "environment": req.Environment, "app": appID})
					h.auditLog(c, "bind_shared_secret", "app", appID, appID, getNestedString(spec, "project"), "",
						map[string]interface{}{"secretName": req.Name, "environment": req.Environment})
					return
				}
			}
		}
	}

	secrets = append(secrets, map[string]interface{}{
		"secretRef":    map[string]interface{}{"name": req.Name},
		"environments": []interface{}{req.Environment},
	})
	runtime["secrets"] = secrets
	spec["runtime"] = runtime
	existing.Object["spec"] = spec

	if _, err := h.K8s.UpdateResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, existing); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "shared secret bound", "name": req.Name, "environment": req.Environment, "app": appID})

	h.auditLog(c, "bind_shared_secret", "app", appID, appID, getNestedString(spec, "project"), "",
		map[string]interface{}{"secretName": req.Name, "environment": req.Environment})
}

func (h *Handler) UnbindSharedSecret(c *gin.Context) {
	appID := c.Param("appId")
	name := c.Param("name")
	env := c.Query("environment")

	existing, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, appID)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "app not found"})
		return
	}

	spec, _, _ := unstructuredNestedMap(existing.Object, "spec")
	runtime, _, _ := unstructuredNestedMap(spec, "runtime")
	if runtime == nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "secret not bound"})
		return
	}

	secrets, _ := runtime["secrets"].([]interface{})
	found := false
	filtered := make([]interface{}, 0, len(secrets))
	for _, s := range secrets {
		if sm, ok := s.(map[string]interface{}); ok {
			if ref, ok := sm["secretRef"].(map[string]interface{}); ok {
				if ref["name"] == name {
					found = true
					envs, _ := sm["environments"].([]interface{})
					leaves := envs // where the app loses the secret; an empty list is everywhere
					if env != "" && len(envs) > 0 {
						leaves = []interface{}{env}
					}
					if refusedWith(c, h.checkSecretBinding(c, spec, leaves, rbac.ActionSecrets)) {
						return
					}
					if env != "" {
						// Remove only the specified environment
						newEnvs := make([]interface{}, 0, len(envs))
						for _, e := range envs {
							if e != env {
								newEnvs = append(newEnvs, e)
							}
						}
						if len(newEnvs) > 0 {
							sm["environments"] = newEnvs
							filtered = append(filtered, sm)
						}
						// If newEnvs is empty, we drop the entire binding
					}
					// If env=="", drop the entire binding (remove from all environments)
					continue
				}
			}
		}
		filtered = append(filtered, s)
	}

	if !found {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "secret not bound"})
		return
	}

	runtime["secrets"] = filtered
	spec["runtime"] = runtime
	existing.Object["spec"] = spec

	if _, err := h.K8s.UpdateResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, existing); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	h.auditLog(c, "unbind_shared_secret", "app", appID, appID, getNestedString(spec, "project"), "",
		map[string]interface{}{"secretName": name, "environment": env})

	c.Status(http.StatusNoContent)
}

func (h *Handler) ListAppSharedSecrets(c *gin.Context) {
	appID := c.Param("appId")

	existing, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, appID)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "app not found"})
		return
	}

	spec, _, _ := unstructuredNestedMap(existing.Object, "spec")
	runtime, _, _ := unstructuredNestedMap(spec, "runtime")
	if runtime == nil {
		c.JSON(http.StatusOK, models.ListResponse{Items: []interface{}{}, Total: 0})
		return
	}

	secrets, _ := runtime["secrets"].([]interface{})
	bound := make([]map[string]interface{}, 0)
	for _, s := range secrets {
		if sm, ok := s.(map[string]interface{}); ok {
			if ref, ok := sm["secretRef"].(map[string]interface{}); ok {
				if name, ok := ref["name"].(string); ok {
					envs, _ := sm["environments"].([]interface{})
					envStrs := make([]string, 0, len(envs))
					for _, e := range envs {
						if es, ok := e.(string); ok {
							envStrs = append(envStrs, es)
						}
					}
					bound = append(bound, map[string]interface{}{
						"name":         name,
						"environments": envStrs,
					})
				}
			}
		}
	}

	c.JSON(http.StatusOK, models.ListResponse{Items: bound, Total: len(bound)})
}
