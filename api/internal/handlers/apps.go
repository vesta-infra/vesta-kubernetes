package handlers

import (
	stderrors "errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"
	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/rbac"
	"kubernetes.getvesta.sh/api/internal/services"
)

// Default pod size presets used when no VestaConfig is found
// defaultPodSizes is used when no VestaConfig declares any. It must stay in step with
// config.podSizeList in the chart's values.yaml, or what an operator sees depends on
// whether a VestaConfig happens to exist. TestDefaultPodSizesMatchChartValues enforces it.
//
// Two families. The balanced sizes run roughly one core per gigabyte, which suits most
// request-handling services. The mem- sizes run a quarter of that -- about one core per
// four gigabytes -- for workloads that hold far more in memory than they compute over:
// JVM services, in-process caches, anything loading a large dataset at startup. Giving
// those a balanced size means either paying for CPU that idles, or being throttled long
// before the memory is used.
var defaultPodSizes = []map[string]interface{}{
	{"name": "xxsmall", "cpu": "50m", "memory": "64Mi", "cpuLimit": "100m", "memoryLimit": "128Mi"},
	{"name": "xsmall", "cpu": "100m", "memory": "128Mi", "cpuLimit": "250m", "memoryLimit": "256Mi"},
	{"name": "small", "cpu": "250m", "memory": "256Mi", "cpuLimit": "500m", "memoryLimit": "512Mi"},
	{"name": "medium", "cpu": "500m", "memory": "512Mi", "cpuLimit": "1", "memoryLimit": "1Gi"},
	{"name": "large", "cpu": "1", "memory": "1Gi", "cpuLimit": "2", "memoryLimit": "2Gi"},
	{"name": "xlarge", "cpu": "2", "memory": "2Gi", "cpuLimit": "4", "memoryLimit": "4Gi"},

	// Memory-optimised: the memory of the next balanced size up, at a quarter of its CPU.
	{"name": "mem-xsmall", "cpu": "62m", "memory": "256Mi", "cpuLimit": "125m", "memoryLimit": "512Mi"},
	{"name": "mem-small", "cpu": "125m", "memory": "512Mi", "cpuLimit": "250m", "memoryLimit": "1Gi"},
	{"name": "mem-medium", "cpu": "250m", "memory": "1Gi", "cpuLimit": "500m", "memoryLimit": "2Gi"},
	{"name": "mem-large", "cpu": "500m", "memory": "2Gi", "cpuLimit": "1", "memoryLimit": "4Gi"},
	{"name": "mem-xlarge", "cpu": "1", "memory": "4Gi", "cpuLimit": "2", "memoryLimit": "8Gi"},
}

func (h *Handler) ListPodSizes(c *gin.Context) {
	// Cluster-scoped: asking for it in a namespace finds nothing, and every custom size used
	// to be hidden behind the defaults that way.
	configs, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaConfigGVR, "", "")
	if err != nil || len(configs.Items) == 0 {
		c.JSON(http.StatusOK, models.ListResponse{Items: defaultPodSizes, Total: len(defaultPodSizes)})
		return
	}

	spec, _, _ := unstructuredNestedMap(configs.Items[0].Object, "spec")
	podSizeList, ok := spec["podSizeList"].([]interface{})
	if !ok || len(podSizeList) == 0 {
		c.JSON(http.StatusOK, models.ListResponse{Items: defaultPodSizes, Total: len(defaultPodSizes)})
		return
	}

	sizes := make([]map[string]interface{}, 0, len(podSizeList))
	for _, item := range podSizeList {
		preset, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		size := map[string]interface{}{"name": preset["name"]}
		if reqs, ok := preset["requests"].(map[string]interface{}); ok {
			if v, ok := reqs["cpu"]; ok {
				size["cpu"] = v
			}
			if v, ok := reqs["memory"]; ok {
				size["memory"] = v
			}
		}
		if lims, ok := preset["limits"].(map[string]interface{}); ok {
			if v, ok := lims["cpu"]; ok {
				size["cpuLimit"] = v
			}
			if v, ok := lims["memory"]; ok {
				size["memoryLimit"] = v
			}
		}
		sizes = append(sizes, size)
	}

	c.JSON(http.StatusOK, models.ListResponse{Items: sizes, Total: len(sizes)})
}

func (h *Handler) CreateApp(c *gin.Context) {
	projectID := c.Param("projectId")
	var req models.CreateAppRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	// A new app has nothing to grandfather, so the issuer annotation is always a mistake.
	if err := checkIssuerAnnotation(req.Ingress, nil, "ingress"); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	// Validate the project has at least one environment
	project, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaProjectGVR, vestaSystemNS, projectID)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "project not found"})
		return
	}
	projectSpec, _, _ := unstructuredNestedMap(project.Object, "spec")
	projectEnvs, _ := projectSpec["environments"].([]interface{})
	if len(projectEnvs) == 0 {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Code:    400,
			Message: "project has no environments; create at least one environment before adding apps",
		})
		return
	}

	environments := make([]string, 0, len(req.Environments))
	for _, e := range req.Environments {
		environments = append(environments, e.Name)
	}
	if refusedWith(c, h.checkEnvironments(c, projectID, environments, rbac.ActionWrite)) {
		return
	}

	// Port names must be unique -- Kubernetes rejects duplicates in the operator's
	// reconcile loop, where the caller would never see the reason.
	if err := validateServicePorts(req.Service, "service"); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	spec := map[string]interface{}{
		"project": projectID,
	}
	if len(req.Environments) > 0 {
		envs := make([]interface{}, len(req.Environments))
		for i, e := range req.Environments {
			envConfig := map[string]interface{}{
				"name": e.Name,
			}
			if e.Replicas != nil {
				envConfig["replicas"] = *e.Replicas
			}
			if e.Autoscale != nil {
				// Convert targetCPU to metrics array format expected by operator
				autoscale := make(map[string]interface{})
				for k, v := range e.Autoscale {
					if k == "targetCPU" {
						// Convert targetCPU -> metrics array
						if cpu, ok := v.(float64); ok {
							cpuInt := int32(cpu)
							autoscale["metrics"] = []map[string]interface{}{
								{"type": "cpu", "targetAverageUtilization": cpuInt},
							}
						}
					} else {
						autoscale[k] = v
					}
				}
				envConfig["autoscale"] = autoscale
			}
			if e.Resources != nil {
				envConfig["resources"] = e.Resources
			}
			if e.Ingress != nil {
				envConfig["ingress"] = e.Ingress
			}
			envs[i] = envConfig
		}
		spec["environments"] = envs
	}
	if req.Git != nil {
		spec["git"] = req.Git
	}
	if req.Build != nil {
		spec["build"] = req.Build
	}
	if req.Image != nil {
		spec["image"] = req.Image
	}
	if req.Runtime != nil {
		spec["runtime"] = req.Runtime
	} else {
		spec["runtime"] = map[string]interface{}{"port": 3000}
	}
	if req.Service != nil {
		spec["service"] = req.Service
	}
	if req.Resources != nil {
		spec["resources"] = req.Resources
	}
	if req.HealthCheck != nil {
		spec["healthCheck"] = req.HealthCheck
	}
	if req.Ingress != nil {
		spec["ingress"] = req.Ingress
	}
	if refusedWith(c, h.checkAttached(c.Request.Context(), nil, req.Name, spec)) {
		return
	}
	if req.Cronjobs != nil {
		cronjobs := make([]interface{}, len(req.Cronjobs))
		for i, cj := range req.Cronjobs {
			cronjobs[i] = cj
		}
		spec["cronjobs"] = cronjobs
	}
	if req.Addons != nil {
		addons := make([]interface{}, len(req.Addons))
		for i, a := range req.Addons {
			addons[i] = a
		}
		spec["addons"] = addons
	}
	if req.CustomConfig != nil {
		spec["customConfig"] = req.CustomConfig
	}

	obj := map[string]interface{}{
		"apiVersion": "kubernetes.getvesta.sh/v1alpha1",
		"kind":       "VestaApp",
		"metadata": map[string]interface{}{
			"name":      req.Name,
			"namespace": vestaSystemNS,
			"labels": map[string]interface{}{
				"kubernetes.getvesta.sh/project": projectID,
			},
		},
		"spec": spec,
	}
	if !req.Start {
		createStopped(obj)
	}

	result, err := h.K8s.CreateResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, obj)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"id":        result.GetName(),
		"name":      result.GetName(),
		"project":   projectID,
		"createdAt": result.GetCreationTimestamp().Format("2006-01-02T15:04:05Z"),
	})

	h.Notifier.Send(c.Request.Context(), services.NotificationEvent{
		Type:        services.EventAppCreated,
		ProjectID:   projectID,
		AppID:       result.GetName(),
		TriggeredBy: c.GetString("userId"),
		Message:     fmt.Sprintf("App %s created in project %s", result.GetName(), projectID),
	})

	h.auditLog(c, "create_app", "app", result.GetName(), result.GetName(), projectID, "", nil)
}

func (h *Handler) ListApps(c *gin.Context) {
	projectID := c.Query("project")
	labelSelector := ""
	if projectID != "" {
		labelSelector = "kubernetes.getvesta.sh/project=" + projectID
	}

	list, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, labelSelector)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	domains := h.appDomains(c.Request.Context(), list.Items)
	items := make([]map[string]interface{}, len(list.Items))
	for i, item := range list.Items {
		spec, _, _ := unstructuredNestedMap(item.Object, "spec")
		status, _, _ := unstructuredNestedMap(item.Object, "status")
		environments, _, _ := unstructuredNestedSlice(item.Object, "spec", "environments")
		items[i] = map[string]interface{}{
			"id":           item.GetName(),
			"name":         item.GetName(),
			"domains":      domains[item.GetName()],
			"namespace":    item.GetNamespace(),
			"project":      getNestedString(spec, "project"),
			"environments": environments,
			"status":       status,
			"createdAt":    item.GetCreationTimestamp().Format("2006-01-02T15:04:05Z"),
		}
	}

	c.JSON(http.StatusOK, models.ListResponse{Items: items, Total: len(items)})
}

func (h *Handler) ListProjectApps(c *gin.Context) {
	projectID := c.Param("projectId")
	labelSelector := "kubernetes.getvesta.sh/project=" + projectID

	list, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, labelSelector)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	items := make([]map[string]interface{}, len(list.Items))
	for i, item := range list.Items {
		spec, _, _ := unstructuredNestedMap(item.Object, "spec")
		status, _, _ := unstructuredNestedMap(item.Object, "status")
		environments, _, _ := unstructuredNestedSlice(item.Object, "spec", "environments")
		items[i] = map[string]interface{}{
			"id":           item.GetName(),
			"name":         item.GetName(),
			"project":      projectID,
			"environments": environments,
			"spec":         spec,
			"status":       status,
			"createdAt":    item.GetCreationTimestamp().Format("2006-01-02T15:04:05Z"),
		}
	}

	c.JSON(http.StatusOK, models.ListResponse{Items: items, Total: len(items)})
}

func (h *Handler) GetApp(c *gin.Context) {
	appID := c.Param("appId")

	result, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, appID)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "app not found"})
		return
	}

	spec, _, _ := unstructuredNestedMap(result.Object, "spec")
	status, _, _ := unstructuredNestedMap(result.Object, "status")
	environments, _, _ := unstructuredNestedSlice(result.Object, "spec", "environments")
	project := getNestedString(spec, "project")

	c.JSON(http.StatusOK, gin.H{
		"id":           result.GetName(),
		"name":         result.GetName(),
		"namespace":    result.GetNamespace(),
		"project":      project,
		"environments": environments,
		"spec":         spec,
		"status":       status,
		"createdAt":    result.GetCreationTimestamp().Format("2006-01-02T15:04:05Z"),
	})
}

func (h *Handler) UpdateApp(c *gin.Context) {
	appID := c.Param("appId")

	// Drop the cached project for this app. A stale entry would have a gate judging the
	// request against a project the app no longer belongs to.
	if h.Scope != nil {
		h.Scope.Invalidate(appID)
	}

	var patch map[string]interface{}
	if err := c.ShouldBindJSON(&patch); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	patchService, _ := patch["service"].(map[string]interface{})
	patchEnvs, _ := patch["environments"].([]interface{})
	if err := validateAppServiceConfig(patchService, patchEnvs); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	var resultName string
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		existing, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, appID)
		if err != nil {
			return err
		}

		spec, _, _ := unstructuredNestedMap(existing.Object, "spec")
		if spec == nil {
			spec = make(map[string]interface{})
		}

		if err := h.checkAppMove(c, patch, spec); err != nil {
			return err
		}
		before, err := splitAppSpec(spec)
		if err != nil {
			return err
		}
		project := getNestedString(spec, "project")
		attached := middlewaresOf(appID, spec)

		if err := validateIngressCertAnnotations(patch, spec); err != nil {
			return errInvalidIngress{err}
		}

		// Capture existing runtime BEFORE applying patch so deep-merge uses the original values
		var existingRuntime map[string]interface{}
		if r, _, _ := unstructuredNestedMap(spec, "runtime"); r != nil {
			existingRuntime = r
		}

		// Capture the per-environment image overrides for the same reason: deploys
		// record what an environment runs in spec.environments[].image, so a config
		// update that omits it must not roll the environment back to spec.image.
		envs, _, _ := unstructuredNestedSlice(spec, "environments")
		existingEnvImages := collectEnvImages(envs)

		existingImage, _, _ := unstructuredNestedMap(spec, "image")
		existingTag := getNestedString(existingImage, "tag")

		// Same reasoning as the image overrides: the certificate selection lives inside
		// spec.ingress, which the shallow merge below replaces wholesale.
		existingCertFields := collectPreservedIngressFields(spec)

		for k, v := range patch {
			if v == nil {
				// Delete the key from spec when value is nil (e.g., healthCheck: null)
				delete(spec, k)
			} else {
				spec[k] = v
			}
		}

		// Deep-merge runtime: restore existing fields (secrets, command, args, env, etc.) not in the patch
		if patchRuntime, ok := patch["runtime"].(map[string]interface{}); ok && existingRuntime != nil {
			spec["runtime"] = mergeRuntime(existingRuntime, patchRuntime)
		}

		// Restore per-environment image overrides the patch left out. An entry that
		// sets "image" (including an explicit null) is respected as written.
		if patchEnvs, ok := patch["environments"].([]interface{}); ok {
			spec["environments"] = restoreEnvImages(patchEnvs, existingEnvImages)
		}

		// Restore what the patch left out -- certificate selection and middleware
		// attachments -- at app level and per environment.
		restorePreservedIngressFields(spec, existingCertFields)

		// Same for the app-level tag: a config update that only sets the repository
		// keeps the deployed tag rather than resetting the app to "latest".
		if patchImage, ok := patch["image"].(map[string]interface{}); ok && existingTag != "" {
			if _, ok := patchImage["tag"]; !ok {
				patchImage["tag"] = existingTag
			}
		}

		if err := h.checkEnvironmentChanges(c, project, before, spec); err != nil {
			return err
		}
		if err := h.checkAttached(c.Request.Context(), attached, appID, spec); err != nil {
			return err
		}

		existing.Object["spec"] = spec

		result, err := h.K8s.UpdateResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, existing)
		if err != nil {
			return err
		}
		resultName = result.GetName()
		return nil
	})

	if err != nil {
		if errors.IsNotFound(err) {
			c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "app not found"})
			return
		}
		// A rejected ingress is the caller's mistake, not a server fault. It is raised
		// inside the retry closure because it compares the patch against the stored spec.
		var invalid errInvalidIngress
		if stderrors.As(err, &invalid) {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: invalid.Error()})
			return
		}
		var refused errRefused
		if stderrors.As(err, &refused) {
			refusedWith(c, refused)
			return
		}
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	if _, set := patch["project"]; set && h.Scope != nil {
		// Again: a request during the update may have cached the project it just left.
		h.Scope.Invalidate(appID)
	}

	c.JSON(http.StatusOK, gin.H{"id": resultName, "name": resultName})

	h.auditLog(c, "update_app", "app", appID, appID, "", "", nil)
}

// mergeRuntime lays a runtime patch over the stored runtime. A field the patch leaves
// out keeps its stored value, and a field the patch sets to null is removed: that is
// how the edit form clears volumes, command or args. Copying the null through instead
// left the old value in place whenever the null did not survive the write.
func mergeRuntime(existing, patch map[string]interface{}) map[string]interface{} {
	merged := make(map[string]interface{}, len(existing)+len(patch))
	for k, v := range existing {
		merged[k] = v
	}
	for k, v := range patch {
		if v == nil {
			delete(merged, k)
		} else {
			merged[k] = v
		}
	}
	return merged
}

// errInvalidIngress marks a validation failure raised inside the update retry closure so
// it can be reported as a 400 rather than being flattened into a 500.
type errInvalidIngress struct{ err error }

func (e errInvalidIngress) Error() string { return e.err.Error() }
func (e errInvalidIngress) Unwrap() error { return e.err }

func (h *Handler) DeleteApp(c *gin.Context) {
	appID := c.Param("appId")

	// Drop the cached project for this app. A stale entry would have a gate judging the
	// request against a project the app no longer belongs to.
	if h.Scope != nil {
		h.Scope.Invalidate(appID)
	}

	if refusedWith(c, h.checkApp(c, appID, rbac.ActionWrite)) {
		return
	}

	// Resolve project for notification before deleting
	var projectID string
	if existing, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, appID); err == nil {
		spec, _, _ := unstructuredNestedMap(existing.Object, "spec")
		projectID = getNestedString(spec, "project")
	}

	if err := h.K8s.DeleteResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, appID); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	if projectID != "" {
		h.Notifier.Send(c.Request.Context(), services.NotificationEvent{
			Type:        services.EventAppDeleted,
			ProjectID:   projectID,
			AppID:       appID,
			TriggeredBy: c.GetString("userId"),
			Message:     fmt.Sprintf("App %s deleted from project %s", appID, projectID),
		})
	}

	h.auditLog(c, "delete_app", "app", appID, appID, projectID, "", nil)

	c.Status(http.StatusNoContent)
}

func (h *Handler) CloneApp(c *gin.Context) {
	appID := c.Param("appId")

	// Drop the cached project for this app. A stale entry would have a gate judging the
	// request against a project the app no longer belongs to.
	if h.Scope != nil {
		h.Scope.Invalidate(appID)
	}

	var req struct {
		Name    string `json:"name" binding:"required"`
		Project string `json:"project,omitempty"`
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
	project := getNestedString(spec, "project")
	if req.Project != "" && req.Project != project {
		if refusedWith(c, h.mayAddApps(c, req.Project)) {
			return
		}
		project = req.Project
	}
	// The copy lists the same environments, in whichever project it goes to.
	if refusedWith(c, h.checkEnvironments(c, project, specEnvironmentNames(spec), rbac.ActionWrite)) {
		return
	}

	// Deep copy spec for the new app
	newSpec := make(map[string]interface{})
	for k, v := range spec {
		newSpec[k] = v
	}
	newSpec["project"] = project
	withoutIngress(newSpec)

	obj := map[string]interface{}{
		"apiVersion": "kubernetes.getvesta.sh/v1alpha1",
		"kind":       "VestaApp",
		"metadata": map[string]interface{}{
			"name":      req.Name,
			"namespace": vestaSystemNS,
			"labels": map[string]interface{}{
				"kubernetes.getvesta.sh/project": project,
			},
		},
		"spec": newSpec,
	}
	createStopped(obj)

	result, err := h.K8s.CreateResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, obj)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"id":         result.GetName(),
		"name":       result.GetName(),
		"project":    project,
		"clonedFrom": appID,
		"createdAt":  result.GetCreationTimestamp().Format("2006-01-02T15:04:05Z"),
	})

	h.auditLog(c, "clone_app", "app", result.GetName(), result.GetName(), project, "",
		map[string]interface{}{"clonedFrom": appID})
}

// preservedIngressFields are the ingress keys that select a certificate. They are preserved across a
// patch that omits them because the update path replaces spec.ingress wholesale: a client
// that PUTs {"ingress":{"domain":..,"tls":true}} — the CLI, an API token, any integration
// that does not first read the app back — would otherwise silently drop the app's SSL
// provider and quietly re-issue its certificate from the instance default.
// preservedIngressFields survive a patch that does not mention them.
//
// The app edit form rebuilds spec.ingress and each environment's ingress from the fields it
// shows, so anything it does not render would be dropped on every save. Certificate
// selection was the first casualty; middlewares were the second -- attaching one and then
// editing anything else about the app silently detached it, because the attachment lives at
// spec.environments[].ingress.middlewares and the form never sends that key.
//
// domainPorts is the same case: it routes a domain to a non-default Service port, and a
// client that does not know about it -- the CLI, an older dashboard -- would otherwise
// send that domain back to the default port on its next save.
//
// A patch that names a field wins, including an explicit null, which clears it.
var preservedIngressFields = []string{"clusterIssuer", "tlsSecretName", "tlsMode", "middlewares", "domainPorts"}

// collectPreservedIngressFields snapshots the fields worth carrying across a patch, at app
// level and for each environment, keyed by environment name ("" for the app level).
func collectPreservedIngressFields(spec map[string]interface{}) map[string]map[string]interface{} {
	out := map[string]map[string]interface{}{}

	if ing, _, _ := unstructuredNestedMap(spec, "ingress"); ing != nil {
		out[""] = pickPreservedFields(ing)
	}

	envs, _, _ := unstructuredNestedSlice(spec, "environments")
	for _, raw := range envs {
		envMap, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		if ing, ok := envMap["ingress"].(map[string]interface{}); ok {
			out[getNestedString(envMap, "name")] = pickPreservedFields(ing)
		}
	}
	return out
}

func pickPreservedFields(ingress map[string]interface{}) map[string]interface{} {
	kept := map[string]interface{}{}
	for _, f := range preservedIngressFields {
		if v, ok := ingress[f]; ok && v != nil && v != "" {
			kept[f] = v
		}
	}
	return kept
}

// restorePreservedIngressFields carries the previous values onto an incoming patch. A patch
// that names a field — including an explicit null, which clears it — wins.
func restorePreservedIngressFields(spec map[string]interface{}, existing map[string]map[string]interface{}) {
	if ing, _, _ := unstructuredNestedMap(spec, "ingress"); ing != nil {
		mergePreservedFields(ing, existing[""])
		spec["ingress"] = ing
	}

	envs, _, _ := unstructuredNestedSlice(spec, "environments")
	for _, raw := range envs {
		envMap, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		ing, ok := envMap["ingress"].(map[string]interface{})
		if !ok {
			continue
		}
		mergePreservedFields(ing, existing[getNestedString(envMap, "name")])
	}
}

func mergePreservedFields(ingress map[string]interface{}, previous map[string]interface{}) {
	for _, f := range preservedIngressFields {
		if v, ok := ingress[f]; ok {
			// An explicit null is a deliberate clear, not an omission.
			if v == nil {
				delete(ingress, f)
			}
			continue
		}
		if v, ok := previous[f]; ok {
			ingress[f] = v
		}
	}
}

// collectEnvImages indexes the image override of each environment by environment
// name. Deploys write the tag they roll out to spec.environments[].image.tag, so
// this is the record of what each environment currently runs.
func collectEnvImages(envs []interface{}) map[string]interface{} {
	images := map[string]interface{}{}
	for _, raw := range envs {
		envMap, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		if img, ok := envMap["image"]; ok && img != nil {
			images[getNestedString(envMap, "name")] = img
		}
	}
	return images
}

// restoreEnvImages carries previously deployed image overrides onto the environments
// of an incoming patch. An environment that omits "image" keeps what it is running;
// one that sets it — including an explicit null, which clears the override — wins.
func restoreEnvImages(patchEnvs []interface{}, existing map[string]interface{}) []interface{} {
	for _, raw := range patchEnvs {
		envMap, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		if img, ok := envMap["image"]; ok {
			if img == nil {
				delete(envMap, "image")
			}
			continue
		}
		if img, ok := existing[getNestedString(envMap, "name")]; ok {
			envMap["image"] = img
		}
	}
	return patchEnvs
}

func getNestedString(m map[string]interface{}, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return s
}

func unstructuredNestedMap(obj map[string]interface{}, fields ...string) (map[string]interface{}, bool, error) {
	var current interface{} = obj
	for _, f := range fields {
		m, ok := current.(map[string]interface{})
		if !ok {
			return nil, false, nil
		}
		current, ok = m[f]
		if !ok {
			return nil, false, nil
		}
	}
	result, ok := current.(map[string]interface{})
	return result, ok, nil
}

func unstructuredNestedSlice(obj map[string]interface{}, fields ...string) ([]interface{}, bool, error) {
	var current interface{} = obj
	for _, f := range fields {
		m, ok := current.(map[string]interface{})
		if !ok {
			return nil, false, nil
		}
		current, ok = m[f]
		if !ok {
			return nil, false, nil
		}
	}
	result, ok := current.([]interface{})
	return result, ok, nil
}
