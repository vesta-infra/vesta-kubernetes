package handlers

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/gin-gonic/gin"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/rbac"
	"kubernetes.getvesta.sh/api/internal/services"
)

// deployStatusURL is where a deploy can be followed. The address carries what the answer is
// worked out from, so nothing has to be stored and any API replica can give it.
func deployStatusURL(appID, deployID, environment, tag string) string {
	q := url.Values{"environment": {environment}}
	if tag != "" {
		q.Set("tag", tag)
	}
	return fmt.Sprintf("/api/v1/apps/%s/deployments/%s?%s", appID, deployID, q.Encode())
}

// GetDeployStatus reports whether a deploy is still under way, running or failed.
func (h *Handler) GetDeployStatus(c *gin.Context) {
	ctx := c.Request.Context()
	appID, environment, tag := c.Param("appId"), c.Query("environment"), c.Query("tag")
	if environment == "" {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "environment is required"})
		return
	}

	app, err := h.K8s.GetResource(ctx, k8s.VestaAppGVR, vestaSystemNS, appID)
	if k8serrors.IsNotFound(err) {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "app not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: fmt.Sprintf("failed to read app: %v", err)})
		return
	}
	if !h.appHasEnvironment(app.Object, environment) {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Code:    400,
			Message: fmt.Sprintf("environment %q not found on app %s", environment, appID),
		})
		return
	}
	spec, _, _ := unstructuredNestedMap(app.Object, "spec")
	project := getNestedString(spec, "project")
	if h.refusedIn(c, project, environment, rbac.ActionDeploy) {
		return
	}

	out := models.DeployStatusResponse{ID: c.Param("deployId"), AppID: appID, Environment: environment}
	if err := h.fillDeployStatus(ctx, &out, spec, tag); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	c.JSON(http.StatusOK, out)
}

func (h *Handler) fillDeployStatus(ctx context.Context, out *models.DeployStatusResponse, spec map[string]interface{}, tag string) error {
	if wanted := environmentTag(spec, out.Environment); tag != "" && wanted != tag {
		out.Status = services.DeploySuperseded
		out.Reason = fmt.Sprintf("%s has since been given the tag %s", out.Environment, wanted)
		return nil
	}
	switch getNestedString(spec, "desiredState") {
	case "sleeping":
		out.Status, out.Reason = services.DeployStopped, "the app is asleep"
		return nil
	case "stopped":
		out.Status, out.Reason = services.DeployStopped, "the app is stopped"
		return nil
	}

	namespace := fmt.Sprintf("%s-%s", getNestedString(spec, "project"), out.Environment)
	deployment, err := h.K8s.Clientset.AppsV1().Deployments(namespace).Get(ctx, out.AppID, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		out.Status = services.DeployDeploying // the operator has not created it yet
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to read deployment: %w", err)
	}
	pods, err := h.K8s.ListPods(ctx, namespace, services.AppPodSelector(out.AppID))
	if err != nil {
		return fmt.Errorf("failed to list pods: %w", err)
	}
	if containers := deployment.Spec.Template.Spec.Containers; len(containers) > 0 {
		out.Image = containers[0].Image
	}
	out.Status, out.Reason = services.DeployStatus(deployment, pods, tag, time.Now())
	if out.Status == services.DeployStopped {
		out.Reason = "the app has no replicas in " + out.Environment
	}
	return nil
}

// environmentTag is the tag an environment is set to run: its own, or the app's.
func environmentTag(spec map[string]interface{}, environment string) string {
	environments, _, _ := unstructuredNestedSlice(spec, "environments")
	for _, raw := range environments {
		env, _ := raw.(map[string]interface{})
		if getNestedString(env, "name") != environment {
			continue
		}
		if image, _ := env["image"].(map[string]interface{}); getNestedString(image, "tag") != "" {
			return getNestedString(image, "tag")
		}
	}
	image, _ := spec["image"].(map[string]interface{})
	return getNestedString(image, "tag")
}
