package handlers

import (
	"errors"
	"net/http"
	"net/mail"

	"github.com/gin-gonic/gin"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/services"
)

// Email the instance sends itself: password resets and invites.

type instanceEmailRequest struct {
	Host     string `json:"host"`
	Port     string `json:"port"`
	Username string `json:"username"`
	From     string `json:"from"`
	// Absent keeps the stored password, empty removes it.
	Password *string `json:"password"`
}

// systemEmailSource says where system mail is sent from: "instance", "project" or "none".
func (h *Handler) systemEmailSource(c *gin.Context) (string, *services.EmailSettings, error) {
	saved, err := h.InstanceEmail.Get(c.Request.Context())
	if err != nil {
		return "", nil, err
	}
	if saved != nil {
		return "instance", saved, nil
	}
	has, err := h.DB.HasEmailChannel()
	if err != nil {
		return "", nil, err
	}
	if has {
		return "project", nil, nil
	}
	return "none", nil, nil
}

// GetInstanceEmail returns the settings, never the password.
func (h *Handler) GetInstanceEmail(c *gin.Context) {
	source, saved, err := h.systemEmailSource(c)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"source": source, "settings": saved})
}

func (h *Handler) SetInstanceEmail(c *gin.Context) {
	var req instanceEmailRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	saved, err := h.InstanceEmail.Save(c.Request.Context(), services.EmailSettings{
		Host: req.Host, Port: req.Port, Username: req.Username, From: req.From,
	}, req.Password, c.GetString("userId"))
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, services.ErrInvalidEmailSettings) {
			code = http.StatusBadRequest
		}
		c.JSON(code, models.ErrorResponse{Code: code, Message: err.Error()})
		return
	}
	h.auditLog(c, "update_settings", "setting", db.SettingInstanceEmail, "instance email", "", "",
		map[string]interface{}{"host": saved.Host, "port": saved.Port, "from": saved.From})
	c.JSON(http.StatusOK, gin.H{"source": "instance", "settings": saved})
}

func (h *Handler) DeleteInstanceEmail(c *gin.Context) {
	if err := h.InstanceEmail.Delete(c.Request.Context()); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	h.auditLog(c, "delete_settings", "setting", db.SettingInstanceEmail, "instance email", "", "", nil)
	c.Status(http.StatusNoContent)
}

// TestInstanceEmail sends a test message through the saved settings and reports what the
// mail server said.
func (h *Handler) TestInstanceEmail(c *gin.Context) {
	var req struct {
		To string `json:"to" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	to, err := mail.ParseAddress(req.To)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "enter a valid email address"})
		return
	}
	if err := h.Notifier.SendInstanceTestEmail(to.Address); err != nil {
		c.JSON(http.StatusBadGateway, models.ErrorResponse{Code: 502, Message: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "sent"})
}
