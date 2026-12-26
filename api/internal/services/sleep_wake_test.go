package services

import (
	"context"
	"testing"
)

// Woken somewhere this process was not told about: by a request, or on another replica.
func TestSweeperNoticesAWakeItWasNotToldAbout(t *testing.T) {
	s := NewSleepSweeper(nil, nil)
	app := func(state string, replicas int64) map[string]interface{} {
		return map[string]interface{}{
			// No environments, so there is nothing to ask Prometheus about.
			"spec":   map[string]interface{}{"desiredState": state, "sleep": map[string]interface{}{"enabled": true, "autoSleep": true}},
			"status": map[string]interface{}{"scaling": map[string]interface{}{"currentReplicas": replicas}},
		}
	}
	s.considerApp(context.Background(), app("running", 1), "web", "")
	first := s.lastWoke["web"]
	s.considerApp(context.Background(), app("sleeping", 0), "web", "")
	s.considerApp(context.Background(), app("running", 1), "web", "")
	if !s.lastWoke["web"].After(first) {
		t.Error("the wake went unnoticed, so the app could be put straight back to sleep")
	}
}
