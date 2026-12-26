package handlers

import (
	stderrors "errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/rbac"
)

func (h *Handler) CreateScheduledDeployment(c *gin.Context) {
	projectID := c.Param("projectId")
	var req struct {
		AppID       string    `json:"appId" binding:"required"`
		Environment string    `json:"environment"`
		Image       string    `json:"image"`
		Tag         string    `json:"tag"`
		ScheduledAt time.Time `json:"scheduledAt" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	if req.ScheduledAt.Before(time.Now()) {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "scheduled time must be in the future"})
		return
	}

	// The app comes from the body, so the route's gate never saw it.
	app, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, req.AppID)
	if err != nil && !k8serrors.IsNotFound(err) {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	var spec map[string]interface{}
	if err == nil {
		spec, _, _ = unstructuredNestedMap(app.Object, "spec")
	}
	if spec == nil || getNestedString(spec, "project") != projectID {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "app not found in this project"})
		return
	}
	if req.Environment != "" && !h.appHasEnvironment(app.Object, req.Environment) {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400,
			Message: fmt.Sprintf("environment %q not found on app %s", req.Environment, req.AppID)})
		return
	}
	if h.refusedSchedule(c, projectID, req.Environment, spec) {
		return
	}

	userID, _ := c.Get("userId")

	sd := &db.ScheduledDeployment{
		AppID:       req.AppID,
		ProjectID:   projectID,
		Environment: req.Environment,
		Image:       req.Image,
		Tag:         req.Tag,
		ScheduledAt: req.ScheduledAt,
		CreatedBy:   userID.(string),
	}

	if err := h.DB.CreateScheduledDeployment(c.Request.Context(), sd); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	h.auditLog(c, "schedule_deploy", "app", req.AppID, req.AppID, projectID, req.Environment, map[string]interface{}{
		"image":       req.Image,
		"tag":         req.Tag,
		"scheduledAt": req.ScheduledAt.Format(time.RFC3339),
	})

	c.JSON(http.StatusCreated, sd)
}

// refusedSchedule is refusedIn for a scheduled deployment. One that names no environment
// changes the image they all fall back to, so it takes the role in every one.
func (h *Handler) refusedSchedule(c *gin.Context, project, environment string, spec map[string]interface{}) bool {
	if environment != "" {
		return h.refusedIn(c, project, environment, rbac.ActionDeploy)
	}
	for _, env := range specEnvironmentNames(spec) {
		if h.refusedIn(c, project, env, rbac.ActionDeploy) {
			return true
		}
	}
	return false
}

func (h *Handler) ListScheduledDeployments(c *gin.Context) {
	projectID := c.Param("projectId")

	items, err := h.DB.ListScheduledDeployments(c.Request.Context(), projectID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	if items == nil {
		items = []db.ScheduledDeployment{}
	}

	c.JSON(http.StatusOK, gin.H{"items": items, "total": len(items)})
}

func (h *Handler) CancelScheduledDeployment(c *gin.Context) {
	id, projectID := c.Param("deploymentId"), c.Param("projectId")

	sd, err := h.DB.GetScheduledDeployment(c.Request.Context(), projectID, id)
	if stderrors.Is(err, db.ErrNotFound) {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "scheduled deployment not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	var spec map[string]interface{}
	if app, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, sd.AppID); err == nil {
		spec, _, _ = unstructuredNestedMap(app.Object, "spec")
	}
	if h.refusedSchedule(c, projectID, sd.Environment, spec) {
		return
	}

	if err := h.DB.CancelScheduledDeployment(c.Request.Context(), projectID, id); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	h.auditLog(c, "cancel_scheduled_deploy", "scheduled_deployment", id, id, c.Param("projectId"), "", nil)

	c.JSON(http.StatusOK, gin.H{"status": "cancelled"})
}
