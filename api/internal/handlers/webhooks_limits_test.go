package handlers

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestOversizedWebhookIsRefused(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/webhooks/:provider", (&Handler{}).ReceiveWebhook)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/webhooks/github", bytes.NewReader(make([]byte, maxWebhookBody+1))))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("got %d, want 413", w.Code)
	}
}

func TestLargePayloadIsNotKeptInTheLog(t *testing.T) {
	payload := map[string]interface{}{"ref": "refs/heads/main"}
	if got := loggedPayload(make([]byte, maxLoggedPayload), payload); got["ref"] != "refs/heads/main" {
		t.Errorf("a normal payload must be kept, got %v", got)
	}
	if got := loggedPayload(make([]byte, maxLoggedPayload+1), payload); got["ref"] != nil || got["omitted"] == nil {
		t.Errorf("a large payload must be replaced, got %v", got)
	}
}
