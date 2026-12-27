package handlers

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"
	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/rbac"
)

const vestaSystemNS = "vesta-system"

func (h *Handler) CreateProject(c *gin.Context) {
	var req models.CreateProjectRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	spec := map[string]interface{}{
		"team": req.Team,
	}
	if req.DisplayName != "" {
		spec["displayName"] = req.DisplayName
	}
	if req.Labels != nil {
		spec["labels"] = req.Labels
	}
	if req.Annotations != nil {
		spec["annotations"] = req.Annotations
	}
	if req.DefaultGit != nil {
		spec["defaultGit"] = req.DefaultGit
	}
	if req.DefaultBuild != nil {
		spec["defaultBuild"] = req.DefaultBuild
	}
	if req.DefaultImage != nil {
		spec["defaultImage"] = req.DefaultImage
	}

	obj := map[string]interface{}{
		"apiVersion": "kubernetes.getvesta.sh/v1alpha1",
		"kind":       "VestaProject",
		"metadata": map[string]interface{}{
			"name":      req.Name,
			"namespace": vestaSystemNS,
		},
		"spec": spec,
	}

	result, err := h.K8s.CreateResource(c.Request.Context(), k8s.VestaProjectGVR, vestaSystemNS, obj)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"id":        result.GetName(),
		"name":      result.GetName(),
		"spec":      spec,
		"createdAt": result.GetCreationTimestamp().Format("2006-01-02T15:04:05Z"),
	})

	h.auditLog(c, "create_project", "project", result.GetName(), result.GetName(), result.GetName(), "", nil)
}

func (h *Handler) ListProjects(c *gin.Context) {
	team := c.Query("team")
	labelSelector := ""
	if team != "" {
		labelSelector = "kubernetes.getvesta.sh/team=" + team
	}

	list, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaProjectGVR, vestaSystemNS, labelSelector)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	// Fetch all apps once to count per project
	allApps, _ := h.K8s.ListResources(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, "")
	appCountByProject := map[string]int{}
	if allApps != nil {
		for _, app := range allApps.Items {
			if labels := app.GetLabels(); labels != nil {
				appCountByProject[labels["kubernetes.getvesta.sh/project"]]++
			}
		}
	}

	items := make([]map[string]interface{}, len(list.Items))
	for i, item := range list.Items {
		spec, _, _ := unstructuredNestedMap(item.Object, "spec")
		status, _, _ := unstructuredNestedMap(item.Object, "status")

		envCount := 0
		if spec != nil {
			if envs, ok := spec["environments"].([]interface{}); ok {
				envCount = len(envs)
			}
		}

		projectName := item.GetName()
		items[i] = map[string]interface{}{
			"id":               projectName,
			"name":             projectName,
			"spec":             spec,
			"status":           status,
			"appCount":         appCountByProject[projectName],
			"environmentCount": envCount,
			"createdAt":        item.GetCreationTimestamp().Format("2006-01-02T15:04:05Z"),
		}
	}

	c.JSON(http.StatusOK, models.ListResponse{Items: items, Total: len(items)})
}

func (h *Handler) GetProject(c *gin.Context) {
	projectID := c.Param("projectId")

	result, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaProjectGVR, vestaSystemNS, projectID)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "project not found"})
		return
	}

	spec, _, _ := unstructuredNestedMap(result.Object, "spec")
	status, _, _ := unstructuredNestedMap(result.Object, "status")

	// Get environments from project spec
	envs := []interface{}{}
	if spec != nil {
		if e, ok := spec["environments"].([]interface{}); ok {
			envs = e
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"id":           result.GetName(),
		"name":         result.GetName(),
		"spec":         spec,
		"status":       status,
		"environments": envs,
		"createdAt":    result.GetCreationTimestamp().Format("2006-01-02T15:04:05Z"),
	})
}

func (h *Handler) UpdateProject(c *gin.Context) {
	projectID := c.Param("projectId")

	existing, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaProjectGVR, vestaSystemNS, projectID)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "project not found"})
		return
	}

	var patch map[string]interface{}
	if err := c.ShouldBindJSON(&patch); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	spec, _, _ := unstructuredNestedMap(existing.Object, "spec")
	if spec == nil {
		spec = map[string]interface{}{}
	}
	before, err := splitProjectSpec(spec)
	if refusedWith(c, err) {
		return
	}
	quotaBefore, err := json.Marshal(spec["quota"])
	if refusedWith(c, err) {
		return
	}
	profileBefore, err := json.Marshal(spec["securityProfile"])
	if refusedWith(c, err) {
		return
	}
	for k, v := range patch {
		spec[k] = v
	}
	if _, set := patch["environments"]; set {
		if refusedWith(c, checkReserved(projectID, specEnvironmentNames(spec)...)) {
			return
		}
	}
	if profile, set := patch["securityProfile"]; set {
		name, isText := profile.(string)
		switch {
		case profile == nil || (isText && name == ""):
			// Back to the platform's.
			delete(spec, "securityProfile")
		case !validProfiles[name]:
			c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "securityProfile must be one of legacy, baseline or restricted, or empty for the platform's"})
			return
		}
	}
	if refusedWith(c, h.checkOwnerChange(c, projectID, "the quota", quotaBefore, spec["quota"])) {
		return
	}
	if refusedWith(c, h.checkOwnerChange(c, projectID, "the security level", profileBefore, spec["securityProfile"])) {
		return
	}
	if refusedWith(c, h.checkProjectChanges(c, projectID, before, spec)) {
		return
	}
	existing.Object["spec"] = spec

	result, err := h.K8s.UpdateResource(c.Request.Context(), k8s.VestaProjectGVR, vestaSystemNS, existing)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"id": result.GetName(), "name": result.GetName()})

	h.auditLog(c, "update_project", "project", projectID, projectID, projectID, "", nil)
}

// splitProjectSpec is splitAppSpec for a project, without what no environment is affected by.
func splitProjectSpec(spec map[string]interface{}) (appSpecParts, error) {
	reaching := make(map[string]interface{}, len(spec))
	for k, v := range spec {
		if k != "displayName" && k != "team" {
			reaching[k] = v
		}
	}
	return splitAppSpec(reaching)
}

// checkProjectChanges refuses an update that reaches an environment the caller may not
// change. Most of a project applies to all of them: pull secrets, network isolation, and
// the labels every app gets.
func (h *Handler) checkProjectChanges(c *gin.Context, project string, before appSpecParts, spec map[string]interface{}) error {
	after, err := splitProjectSpec(spec)
	if err != nil {
		return err
	}
	names, _ := changedEnvironments(before, after)
	if before.shared != after.shared {
		names = append(sortedKeys(before.environments), names...)
	}
	if len(names) == 0 {
		return nil
	}
	return h.checkEnvironments(c, project, names, rbac.ActionWrite)
}

// checkOwnerChange refuses a change to a limit the project's apps are held to, from anyone
// but its owner. For the quota that is what the route setting one environment's asks: it is
// what those are cut from, so it cannot be easier to change.
func (h *Handler) checkOwnerChange(c *gin.Context, project, what string, before []byte, value interface{}) error {
	after, err := json.Marshal(value)
	if err != nil || bytes.Equal(before, after) {
		return err
	}
	if !h.roleAllowsIn(c, project, "", rbac.ActionAdmin) {
		return errRefused{http.StatusForbidden, "insufficient permissions: changing " + what + " needs " + rbac.RequiredRole(rbac.ActionAdmin) + " on " + project}
	}
	return h.checkEnvironments(c, project, nil, rbac.ActionAdmin)
}

func (h *Handler) DeleteProject(c *gin.Context) {
	projectID := c.Param("projectId")

	if refusedWith(c, h.checkEnvironments(c, projectID, nil, rbac.ActionWrite)) {
		return
	}

	if err := h.K8s.DeleteResource(c.Request.Context(), k8s.VestaProjectGVR, vestaSystemNS, projectID); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	// Left behind, these would describe apps for a project of the same name created later.
	if err := h.DB.DeleteProjectConfigSources(c.Request.Context(), projectID); err != nil {
		log.Printf("[config-sync] could not forget the sources of %s: %v", projectID, err)
	}

	h.auditLog(c, "delete_project", "project", projectID, projectID, projectID, "", nil)

	c.Status(http.StatusNoContent)
}

// ─── Project Members ─────────────────────────────────────────────────────────

func (h *Handler) ListProjectMembers(c *gin.Context) {
	projectID := c.Param("projectId")

	members, err := h.DB.ListProjectMembers(c.Request.Context(), projectID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	if members == nil {
		members = []db.ProjectMember{}
	}

	c.JSON(http.StatusOK, models.ListResponse{Items: members, Total: len(members)})
}

func (h *Handler) AddProjectMember(c *gin.Context) {
	projectID := c.Param("projectId")

	var req struct {
		UserID string `json:"userId" binding:"required"`
		Role   string `json:"role"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	if req.Role == "" {
		req.Role = rbac.RoleOwner
	}
	// Any project-scoped role is now acceptable. The column was always free text; only this
	// check restricted it, so "owner" was the sole value any install ever held.
	//
	// Global roles are refused: recorded here, "admin" would rank above owner and read as a
	// project membership more powerful than the project's owner.
	if !rbac.Valid(req.Role) {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Code: 400, Message: "invalid role: must be one of owner, maintainer, deployer, viewer"})
		return
	}

	if err := h.DB.AddProjectMember(c.Request.Context(), projectID, req.UserID, req.Role); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	h.auditLog(c, "add_project_member", "project", projectID, projectID, projectID, "",
		map[string]interface{}{"userId": req.UserID, "role": req.Role})

	c.JSON(http.StatusCreated, gin.H{"projectId": projectID, "userId": req.UserID, "role": req.Role})
}

func (h *Handler) RemoveProjectMember(c *gin.Context) {
	projectID := c.Param("projectId")
	userID := c.Param("userId")

	if err := h.DB.RemoveProjectMember(c.Request.Context(), projectID, userID); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	h.auditLog(c, "remove_project_member", "project", projectID, projectID, projectID, "",
		map[string]interface{}{"userId": userID})

	c.Status(http.StatusNoContent)
}
