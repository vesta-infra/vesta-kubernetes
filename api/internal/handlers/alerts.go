package handlers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/models"
)

func (h *Handler) CreateAlertRule(c *gin.Context) {
	projectID := c.Param("projectId")

	var req struct {
		AppID           string   `json:"appId"`
		Name            string   `json:"name" binding:"required"`
		Metric          string   `json:"metric" binding:"required"`
		Operator        string   `json:"operator" binding:"required"`
		Threshold       *float64 `json:"threshold" binding:"required"` // a pointer, or 0 would count as missing
		DurationSeconds int      `json:"durationSeconds"`
		Environment     string   `json:"environment"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	validMetrics := map[string]bool{"cpu": true, "memory": true, "restarts": true, "replicas": true, "http_error_rate": true}
	if !validMetrics[req.Metric] {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "invalid metric"})
		return
	}

	validOps := map[string]bool{">": true, "<": true, ">=": true, "<=": true, "=": true}
	if !validOps[req.Operator] {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "invalid operator"})
		return
	}

	if req.DurationSeconds <= 0 {
		req.DurationSeconds = 60
	}

	rule, err := h.DB.CreateAlertRule(c.Request.Context(), &db.AlertRule{
		ProjectID:       projectID,
		AppID:           req.AppID,
		Name:            req.Name,
		Metric:          req.Metric,
		Operator:        req.Operator,
		Threshold:       *req.Threshold,
		DurationSeconds: req.DurationSeconds,
		Environment:     req.Environment,
		Enabled:         true,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	c.JSON(http.StatusCreated, rule)
}

func (h *Handler) ListAlertRules(c *gin.Context) {
	projectID := c.Param("projectId")

	rules, err := h.DB.ListAlertRules(c.Request.Context(), projectID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	if rules == nil {
		rules = []db.AlertRule{}
	}

	states, err := h.DB.ListAlertStates(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	describeAlerts(rules, states)

	c.JSON(http.StatusOK, gin.H{"items": rules, "total": len(rules)})
}

func (h *Handler) UpdateAlertRule(c *gin.Context) {
	ruleID := c.Param("ruleId")

	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	if err := h.DB.UpdateAlertRule(c.Request.Context(), c.Param("projectId"), ruleID, req.Enabled); err != nil {
		alertRuleError(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"id": ruleID, "enabled": req.Enabled})
}

func (h *Handler) DeleteAlertRule(c *gin.Context) {
	ruleID := c.Param("ruleId")

	if err := h.DB.DeleteAlertRule(c.Request.Context(), c.Param("projectId"), ruleID); err != nil {
		alertRuleError(c, err)
		return
	}

	c.Status(http.StatusNoContent)
}

func alertRuleError(c *gin.Context, err error) {
	if errors.Is(err, db.ErrNotFound) {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "alert rule not found"})
		return
	}
	c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
}

// describeAlerts adds where each rule is firing, and why it cannot be checked. Without the
// second a rule that can never fire looks the same as one with nothing to report.
func describeAlerts(rules []db.AlertRule, states []db.AlertState) {
	index := map[string]int{}
	for i := range rules {
		index[rules[i].ID] = i
	}
	for _, s := range states {
		i, ok := index[s.RuleID]
		if !ok {
			continue
		}
		where := s.AppID + " in " + s.Environment
		if s.Firing {
			rules[i].Firing = append(rules[i].Firing, where)
		}
		if s.Problem != "" && rules[i].Problem == "" {
			rules[i].Problem = where + ": " + s.Problem
		}
	}
}
