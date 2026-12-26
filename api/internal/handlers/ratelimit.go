package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/rbac"
)

// Rate limit annotation keys for common ingress controllers
var rateLimitAnnotationKeys = []string{
	// nginx
	"nginx.ingress.kubernetes.io/limit-rps",
	"nginx.ingress.kubernetes.io/limit-rpm",
	"nginx.ingress.kubernetes.io/limit-connections",
	"nginx.ingress.kubernetes.io/limit-burst-multiplier",
	"nginx.ingress.kubernetes.io/limit-whitelist",
	// Read by nothing since Traefik 1. Still accepted so existing callers do not break.
	"traefik.ingress.kubernetes.io/rate-limit",
}

// rateLimitProxiesKey records how many proxies stand in front of Traefik, which decides
// whose address is counted. It is written on every save: the operator enforces limits on
// Traefik only where it is present, so ones saved while Traefik ignored them do not spring
// to life on an upgrade.
const rateLimitProxiesKey = "kubernetes.getvesta.sh/rate-limit-proxies"

// cleanRateLimits checks the values and drops the ones that mean "no limit".
func cleanRateLimits(limits map[string]string) (map[string]string, error) {
	allowed := map[string]bool{}
	for _, k := range rateLimitAnnotationKeys {
		allowed[k] = true
	}
	out := map[string]string{}
	for key, value := range limits {
		if !allowed[key] {
			return nil, fmt.Errorf("invalid rate limit annotation: %s", key)
		}
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if strings.Contains(key, "/limit-") && !strings.HasSuffix(key, "/limit-whitelist") {
			n, err := strconv.ParseInt(value, 10, 32)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("%s must be a whole number, 0 or more; got %q", strings.SplitN(key, "/", 2)[1], value)
			}
			if n == 0 {
				continue
			}
		}
		out[key] = value
	}
	return out, nil
}

// ingressController says what enforces an environment's limits: "traefik", "nginx", "other",
// or "" when that cannot be told yet. The Ingress knows best; without one this follows the
// operator's own order of preference.
func (h *Handler) ingressController(ctx context.Context, app map[string]interface{}, namespace, name string) string {
	class := ""
	if ing, err := h.K8s.GetResource(ctx, k8s.IngressGVR, namespace, name); err == nil {
		class, _, _ = unstructured.NestedString(ing.Object, "spec", "ingressClassName")
	}
	if class == "" {
		class, _, _ = unstructured.NestedString(app, "spec", "ingress", "ingressClassName")
	}
	if class == "" {
		if configs, err := h.K8s.ListResources(ctx, k8s.VestaConfigGVR, "", ""); err == nil {
			for _, item := range configs.Items {
				if class, _, _ = unstructured.NestedString(item.Object, "spec", "ingressClassName"); class != "" {
					break
				}
			}
		}
	}
	if class == "" {
		if classes, err := h.K8s.ListResources(ctx, k8s.IngressClassGVR, "", ""); err == nil {
			for _, item := range classes.Items {
				if item.GetAnnotations()["ingressclass.kubernetes.io/is-default-class"] == "true" {
					class = item.GetName()
				}
			}
		}
	}
	switch lower := strings.ToLower(class); {
	case lower == "":
		return ""
	case strings.Contains(lower, "traefik"):
		return "traefik"
	case strings.Contains(lower, "nginx"):
		return "nginx"
	}
	return "other"
}

func (h *Handler) GetRateLimits(c *gin.Context) {
	appID := c.Param("appId")
	env := c.Query("environment")

	if env == "" {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "environment is required"})
		return
	}

	app, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, appID)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "app not found"})
		return
	}

	// Read rate limits from the CRD's per-environment ingress annotations
	envs, _, _ := unstructuredNestedSlice(app.Object, "spec", "environments")
	limits := map[string]string{}
	found, savedForTraefik, proxies := false, false, 0
	for _, e := range envs {
		em, ok := e.(map[string]interface{})
		if !ok {
			continue
		}
		if name, _ := em["name"].(string); name == env {
			found = true
			if ingCfg, ok := em["ingress"].(map[string]interface{}); ok {
				if ann, ok := ingCfg["annotations"].(map[string]interface{}); ok {
					for _, key := range rateLimitAnnotationKeys {
						if v, ok := ann[key].(string); ok {
							limits[key] = v
						}
					}
					if v, ok := ann[rateLimitProxiesKey].(string); ok {
						savedForTraefik = true
						proxies, _ = strconv.Atoi(v)
					}
				}
			}
			break
		}
	}

	if !found {
		c.JSON(http.StatusOK, gin.H{"limits": map[string]string{}, "ingressFound": false})
		return
	}

	project, _, _ := unstructured.NestedString(app.Object, "spec", "project")
	controller := h.ingressController(c.Request.Context(), app.Object, project+"-"+env, appID)
	c.JSON(http.StatusOK, gin.H{
		"limits": limits, "ingressFound": true, "ingress": appID,
		"controller": controller, "proxies": proxies,
		"enforced": controller == "nginx" || (controller == "traefik" && savedForTraefik),
	})
}

func (h *Handler) UpdateRateLimits(c *gin.Context) {
	appID := c.Param("appId")

	var req struct {
		Environment string            `json:"environment" binding:"required"`
		Limits      map[string]string `json:"limits" binding:"required"`
		// Proxies in front of Traefik. Left as it was when absent.
		Proxies *int `json:"proxies"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	limits, err := cleanRateLimits(req.Limits)
	if err == nil && req.Proxies != nil && (*req.Proxies < 0 || *req.Proxies > 10) {
		err = fmt.Errorf("proxies must be between 0 and 10")
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	req.Limits = limits

	app, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, appID)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "app not found"})
		return
	}
	appSpec, _, _ := unstructuredNestedMap(app.Object, "spec")
	project := getNestedString(appSpec, "project")
	if h.refusedIn(c, project, req.Environment, rbac.ActionWrite) {
		return
	}

	// Build the annotations map: keep existing non-rate-limit annotations, then apply new limits
	envs, _, _ := unstructuredNestedSlice(app.Object, "spec", "environments")
	envIndex := -1
	for i, e := range envs {
		em, ok := e.(map[string]interface{})
		if !ok {
			continue
		}
		if name, _ := em["name"].(string); name == req.Environment {
			envIndex = i
			break
		}
	}

	if envIndex == -1 {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "environment not found in app spec"})
		return
	}

	// Read current per-env ingress annotations
	existingAnnotations := map[string]interface{}{}
	if envMap, ok := envs[envIndex].(map[string]interface{}); ok {
		if ingCfg, ok := envMap["ingress"].(map[string]interface{}); ok {
			if ann, ok := ingCfg["annotations"].(map[string]interface{}); ok {
				existingAnnotations = ann
			}
		}
	}

	// Remove all rate limit keys from existing, then add new ones
	for _, key := range rateLimitAnnotationKeys {
		delete(existingAnnotations, key)
	}
	proxies, _ := existingAnnotations[rateLimitProxiesKey].(string)
	if req.Proxies != nil {
		proxies = strconv.Itoa(*req.Proxies)
	}
	if proxies == "" {
		proxies = "0"
	}
	delete(existingAnnotations, rateLimitProxiesKey)
	for key, value := range req.Limits {
		existingAnnotations[key] = value
	}
	if len(req.Limits) > 0 {
		existingAnnotations[rateLimitProxiesKey] = proxies
	}

	// Build a strategic merge patch for the VestaApp CRD
	// Preserve all existing fields — only update ingress annotations for the target environment
	envPatch := make([]interface{}, len(envs))
	for i := range envs {
		em, _ := envs[i].(map[string]interface{})
		if i == envIndex {
			// Deep copy the env map and only update annotations within ingress
			envCopy := make(map[string]interface{}, len(em))
			for k, v := range em {
				envCopy[k] = v
			}
			ingress := map[string]interface{}{}
			if existing, ok := em["ingress"].(map[string]interface{}); ok {
				for k, v := range existing {
					ingress[k] = v
				}
			}
			ingress["annotations"] = existingAnnotations
			envCopy["ingress"] = ingress
			envPatch[i] = envCopy
		} else {
			envPatch[i] = em
		}
	}

	patchData, _ := json.Marshal(map[string]interface{}{
		"spec": map[string]interface{}{
			"environments": envPatch,
		},
	})

	if _, err := h.K8s.PatchResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, appID, patchData); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "rate limits updated", "limits": req.Limits})

	meta := make(map[string]interface{}, len(req.Limits))
	for k, v := range req.Limits {
		meta[k] = v
	}
	h.auditLog(c, "update_rate_limits", "app", appID, appID, project, req.Environment, meta)
}
