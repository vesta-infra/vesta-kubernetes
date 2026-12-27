package handlers

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	"kubernetes.getvesta.sh/api/internal/k8s"
)

const (
	healthTimeout = 12 * time.Second
	appLabel      = "kubernetes.getvesta.sh/app"
)

// GetHealthDashboard returns an aggregated health overview of all apps.
func (h *Handler) GetHealthDashboard(c *gin.Context) {
	projectFilter := c.Query("projectId")

	// An error the page can show is better than one that never finishes loading.
	ctx, cancel := context.WithTimeout(c.Request.Context(), healthTimeout)
	defer cancel()

	appsList, err := h.K8s.ListResources(ctx, k8s.VestaAppGVR, vestaSystemNS, "")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"code": 500, "message": fmt.Sprintf("failed to list apps: %v", err)})
		return
	}

	// One request for every app's pods. Asking app by app took longer the more apps there
	// were, until the page asked again before the last answer had arrived.
	pods, err := h.K8s.ListPods(ctx, "", appLabel)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"code": 500, "message": fmt.Sprintf("failed to list pods: %v", err)})
		return
	}
	podsByApp := map[string][]corev1.Pod{}
	for _, pod := range pods {
		key := pod.Namespace + "/" + pod.Labels[appLabel]
		podsByApp[key] = append(podsByApp[key], pod)
	}

	type appHealth struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Project string `json:"project"`
		Phase   string `json:"phase"`
		// Reason and Message explain a non-Running phase; without them the table
		// showed a status with no way to find out what went wrong.
		Reason     string `json:"reason,omitempty"`
		Message    string `json:"message,omitempty"`
		Replicas   int64  `json:"replicas"`
		ReadyPods  int    `json:"readyPods"`
		TotalPods  int    `json:"totalPods"`
		Restarts   int32  `json:"restarts"`
		URL        string `json:"url,omitempty"`
		LastDeploy string `json:"lastDeployedAt,omitempty"`
		SleepMode  bool   `json:"sleepMode"`
	}

	var results []appHealth
	statusCounts := map[string]int{
		"Running": 0, "Deploying": 0, "Pending": 0, "Degraded": 0,
		"CrashLoopBackOff": 0, "Failed": 0, "Sleeping": 0,
	}

	for _, app := range appsList.Items {
		spec, _, _ := unstructuredNestedMap(app.Object, "spec")
		status, _, _ := unstructuredNestedMap(app.Object, "status")

		project := getNestedString(spec, "project")
		if projectFilter != "" && project != projectFilter {
			continue
		}

		phase := getNestedString(status, "phase")
		if phase == "" {
			phase = "Pending"
		}
		statusCounts[phase]++

		sleepSpec, _, _ := unstructuredNestedMap(spec, "sleep")
		sleepEnabled := false
		if sleepSpec != nil {
			if v, ok := sleepSpec["enabled"].(bool); ok {
				sleepEnabled = v
			}
		}

		replicas := int64(1)
		if r, ok := status["replicas"]; ok {
			if v, ok := r.(int64); ok {
				replicas = v
			}
		}

		ah := appHealth{
			ID:         app.GetName(),
			Name:       app.GetName(),
			Project:    project,
			Phase:      phase,
			Reason:     getNestedString(status, "reason"),
			Message:    getNestedString(status, "message"),
			Replicas:   replicas,
			URL:        getNestedString(status, "url"),
			LastDeploy: getNestedString(status, "lastDeployedAt"),
			SleepMode:  sleepEnabled,
		}

		// Try to get pod information for this app
		envs, _, _ := unstructuredNestedSlice(app.Object, "spec", "environments")
		if len(envs) > 0 {
			firstEnv, ok := envs[0].(map[string]interface{})
			if ok {
				envName := ""
				if n, ok := firstEnv["name"].(string); ok {
					envName = n
				}
				if envName != "" {
					for _, pod := range podsByApp[fmt.Sprintf("%s-%s/%s", project, envName, app.GetName())] {
						ah.TotalPods++
						if pod.Status.Phase == "Running" {
							ready := true
							for _, cs := range pod.Status.ContainerStatuses {
								if !cs.Ready {
									ready = false
								}
								ah.Restarts += cs.RestartCount
							}
							if ready {
								ah.ReadyPods++
							}
						}
					}
				}
			}
		}

		results = append(results, ah)
	}

	c.JSON(http.StatusOK, gin.H{
		"apps":    results,
		"total":   len(results),
		"summary": statusCounts,
	})
}
