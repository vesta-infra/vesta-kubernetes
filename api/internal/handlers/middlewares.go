package handlers

import (
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/rbac"
)

// middlewareTypes are the types the operator knows how to compile. Keeping the list here
// as well as in the CRD enum lets the API reject a bad type with a message naming the
// valid ones, rather than passing it to the API server for a schema error the UI cannot
// render usefully.
var middlewareTypes = map[string]bool{
	"rateLimit": true, "basicAuth": true, "ipAllowList": true, "headers": true,
	"stripPrefix": true, "compress": true, "retry": true, "circuitBreaker": true,
	"buffering": true, "raw": true,
}

// bodyFieldForType maps a type to the spec field carrying its configuration. The operator
// refuses to compile a spec whose body does not match its type; catching it here turns
// that into a 400 at the moment of editing instead of a resource that reports itself
// broken some seconds later.
var bodyFieldForType = map[string]string{
	"rateLimit": "rateLimit", "basicAuth": "basicAuth", "ipAllowList": "ipAllowList",
	"headers": "headers", "stripPrefix": "stripPrefix", "compress": "compress",
	"retry": "retry", "circuitBreaker": "circuitBreaker", "buffering": "buffering",
	"raw": "raw",
}

// dnsName is the subset of names Kubernetes accepts for an object, checked here so the
// error names the field rather than arriving as an API server rejection.
var dnsName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

type middlewareRequest struct {
	Name        string                 `json:"name"`
	Type        string                 `json:"type"`
	DisplayName string                 `json:"displayName"`
	Description string                 `json:"description"`
	Project     string                 `json:"project"`
	App         string                 `json:"app"`
	Environment string                 `json:"environment"`
	Config      map[string]interface{} `json:"config"`

	// ConfigRaw carries a raw middleware pasted as YAML or JSON, for type "raw". It is
	// parsed server-side so the UI needs no YAML parser of its own -- two parsers would be
	// two sets of rules about what is accepted, and they would drift.
	ConfigRaw string `json:"configRaw"`
}

func (h *Handler) ListMiddlewares(c *gin.Context) {
	list, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaMiddlewareGVR, vestaSystemNS, "")
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "failed to list middlewares: " + err.Error()})
		return
	}

	uses, err := h.middlewareUses(c.Request.Context())
	if refusedWith(c, err) {
		return
	}
	dashboard := h.dashboardGuards(c.Request.Context())

	project := c.Query("project")
	out := make([]map[string]interface{}, 0, len(list.Items))
	for i := range list.Items {
		item, visible := h.middlewareFor(c, &list.Items[i], uses, dashboard)
		if !visible {
			continue
		}
		// A middleware scoped to one project is not offered to another. An unscoped one
		// is platform-wide and always listed.
		if project != "" {
			if scoped, _ := item["project"].(string); scoped != "" && scoped != project {
				continue
			}
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		return fmt.Sprint(out[i]["name"]) < fmt.Sprint(out[j]["name"])
	})

	c.JSON(http.StatusOK, gin.H{"middlewares": out})
}

func (h *Handler) GetMiddleware(c *gin.Context) {
	obj, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaMiddlewareGVR, vestaSystemNS, c.Param("name"))
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "middleware not found"})
		return
	}
	uses, err := h.middlewareUses(c.Request.Context())
	if refusedWith(c, err) {
		return
	}
	item, visible := h.middlewareFor(c, obj, uses, h.dashboardGuards(c.Request.Context()))
	if !visible {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "middleware not found"})
		return
	}
	c.JSON(http.StatusOK, item)
}

func (h *Handler) CreateMiddleware(c *gin.Context) {
	var req middlewareRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "invalid request body: " + err.Error()})
		return
	}

	if err := req.resolveRawConfig(); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	req.Name = strings.TrimSpace(req.Name)
	if !dnsName.MatchString(req.Name) || len(req.Name) > 253 {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400,
			Message: "name must be lowercase letters, digits and dashes, starting and ending with a letter or digit"})
		return
	}
	if err := validateMiddlewarePayload(req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	// An app can name a middleware that does not exist yet, and creating it changes that app.
	uses, err := h.middlewareUses(c.Request.Context())
	if refusedWith(c, err) || refusedWith(c, h.checkMiddleware(c, middlewareSpecFrom(req), uses[req.Name])) {
		return
	}

	if _, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaMiddlewareGVR, vestaSystemNS, req.Name); err == nil {
		c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409, Message: "a middleware with that name already exists"})
		return
	}

	// basicAuth credentials are hashed into a Secret before anything is written, so the
	// resource created below carries a reference and never a password.
	if req.Type == "basicAuth" {
		prepared, err := h.prepareBasicAuth(c, req.Name, req.Config)
		if err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
			return
		}
		req.Config = prepared
	}

	obj := map[string]interface{}{
		"apiVersion": "kubernetes.getvesta.sh/v1alpha1",
		"kind":       "VestaMiddleware",
		"metadata": map[string]interface{}{
			"name":      req.Name,
			"namespace": vestaSystemNS,
		},
		"spec": middlewareSpecFrom(req),
	}

	created, err := h.K8s.CreateResource(c.Request.Context(), k8s.VestaMiddlewareGVR, vestaSystemNS, obj)
	if err != nil {
		// The Secret was written first, so a failure here would otherwise leave
		// credentials behind for a middleware that does not exist.
		if req.Type == "basicAuth" {
			_ = h.deleteCredentialsSecret(c.Request.Context(), req.Name)
		}
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "failed to create middleware: " + err.Error()})
		return
	}
	c.JSON(http.StatusCreated, middlewareToResponse(created))
}

func (h *Handler) UpdateMiddleware(c *gin.Context) {
	name := c.Param("name")

	var req middlewareRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "invalid request body: " + err.Error()})
		return
	}
	req.Name = name
	if err := req.resolveRawConfig(); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	if err := validateMiddlewarePayload(req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	// Both the project it belongs to now and the one it would.
	obj, uses, ok := h.existingMiddleware(c)
	if !ok || refusedWith(c, h.checkMiddleware(c, middlewareSpecFrom(req), uses)) {
		return
	}
	stored, _, _ := unstructuredNestedMap(obj.Object, "spec")
	if refusedWith(c, checkNewLimits(stored, middlewareSpecFrom(req), uses)) {
		return
	}
	if h.guardsDashboard(c, name, middlewareSpecFrom(req)) {
		return
	}

	if req.Type == "basicAuth" {
		prepared, prepErr := h.prepareBasicAuth(c, name, req.Config)
		if prepErr != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: prepErr.Error()})
			return
		}
		req.Config = prepared
	}

	obj.Object["spec"] = middlewareSpecFrom(req)
	updated, err := h.K8s.UpdateResource(c.Request.Context(), k8s.VestaMiddlewareGVR, vestaSystemNS, obj)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "failed to update middleware: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, middlewareToResponse(updated))
}

// DeleteMiddleware refuses while apps still reference it. Traefik drops an entire router
// whose middleware is missing, so deleting one still in use does not degrade a route --
// it takes the site off the internet.
func (h *Handler) DeleteMiddleware(c *gin.Context) {
	name := c.Param("name")

	_, uses, ok := h.existingMiddleware(c)
	if !ok || h.guardsDashboard(c, name, nil) {
		return
	}
	users := make([]string, 0, len(uses))
	for _, use := range uses {
		if use.environment == "" {
			use.environment = "every environment"
		}
		users = append(users, use.app+"/"+use.environment)
	}
	sort.Strings(users)
	if len(users) > 0 && c.Query("force") != "true" {
		c.JSON(http.StatusConflict, gin.H{
			"code":       409,
			"message":    fmt.Sprintf("middleware is still attached to %d app/environment pair(s); detach it first, or retry with ?force=true", len(users)),
			"attachedTo": users,
		})
		return
	}

	if err := h.K8s.DeleteResource(c.Request.Context(), k8s.VestaMiddlewareGVR, vestaSystemNS, name); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "failed to delete middleware: " + err.Error()})
		return
	}
	// Only the source Secret. The operator withdraws the projected copies, since it is
	// the one that recorded where they went.
	if err := h.deleteCredentialsSecret(c.Request.Context(), name); err != nil {
		c.JSON(http.StatusOK, gin.H{
			"message": "middleware deleted, but its credentials secret could not be removed: " + err.Error(),
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "middleware deleted"})
}

// GetAppMiddlewares returns the ordered middleware list in force for one environment,
// and says whether it was inherited from the app or set on the environment -- the UI
// needs the distinction to show "inherited" rather than implying the env owns the list.
func (h *Handler) GetAppMiddlewares(c *gin.Context) {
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

	names, inherited := resolveMiddlewaresForEnv(app.Object, env)
	controller := ""
	if len(names) > 0 {
		project, _, _ := unstructured.NestedString(app.Object, "spec", "project")
		controller = h.ingressController(c.Request.Context(), app.Object, project+"-"+env, appID)
	}
	c.JSON(http.StatusOK, gin.H{
		"middlewares": names,
		"inherited":   inherited,
		"environment": env,
		// What each does less of, or not at all, on this app's ingress controller.
		"notices": h.middlewareNotices(c.Request.Context(), controller, names),
	})
}

// UpdateAppMiddlewares sets the ordered list for one environment. An empty list is stored
// as an empty list rather than removed, because the two mean different things: absent
// inherits the app-level middlewares, empty applies none.
func (h *Handler) UpdateAppMiddlewares(c *gin.Context) {
	appID := c.Param("appId")

	var req struct {
		Environment string   `json:"environment"`
		Middlewares []string `json:"middlewares"`
		Inherit     bool     `json:"inherit"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "invalid request body: " + err.Error()})
		return
	}
	if req.Environment == "" {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "environment is required"})
		return
	}

	// Referencing a middleware that does not exist would take the router down once the
	// annotation is written, so the names are checked before anything is stored.
	for _, name := range req.Middlewares {
		if _, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaMiddlewareGVR, vestaSystemNS, name); err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "no such middleware: " + name})
			return
		}
	}
	if dup := firstDuplicate(req.Middlewares); dup != "" {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "middleware listed twice: " + dup})
		return
	}

	app, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, appID)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "app not found"})
		return
	}

	project, _, _ := unstructured.NestedString(app.Object, "spec", "project")
	if h.refusedIn(c, project, req.Environment, rbac.ActionWrite) {
		return
	}

	appSpec, _, _ := unstructuredNestedMap(app.Object, "spec")
	attached := middlewaresOf(appID, appSpec)

	envs, _, _ := unstructuredNestedSlice(app.Object, "spec", "environments")
	found := false
	for _, e := range envs {
		em, ok := e.(map[string]interface{})
		if !ok {
			continue
		}
		if name, _ := em["name"].(string); name != req.Environment {
			continue
		}
		found = true

		ingCfg, _ := em["ingress"].(map[string]interface{})
		if ingCfg == nil {
			ingCfg = map[string]interface{}{}
			em["ingress"] = ingCfg
		}

		if req.Inherit {
			// Removing the key is what restores inheritance; storing [] would pin the
			// environment to "no middlewares" instead.
			delete(ingCfg, "middlewares")
		} else {
			refs := make([]interface{}, 0, len(req.Middlewares))
			for _, name := range req.Middlewares {
				refs = append(refs, name)
			}
			ingCfg["middlewares"] = refs
		}
		break
	}
	if !found {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "environment not found on this app: " + req.Environment})
		return
	}

	if err := unstructured.SetNestedSlice(app.Object, envs, "spec", "environments"); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "failed to update app: " + err.Error()})
		return
	}
	appSpec, _, _ = unstructuredNestedMap(app.Object, "spec")
	if refusedWith(c, h.checkAttached(c.Request.Context(), attached, appID, appSpec)) {
		return
	}
	if _, err := h.K8s.UpdateResource(c.Request.Context(), k8s.VestaAppGVR, vestaSystemNS, app); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "failed to update app: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "middlewares updated", "middlewares": req.Middlewares})
}

// resolveMiddlewaresForEnv mirrors the operator's resolution exactly: a per-environment
// list replaces the app-level one, including when empty; an absent one inherits. The two
// must agree, or the UI shows something other than what is served.
func resolveMiddlewaresForEnv(app map[string]interface{}, env string) (names []string, inherited bool) {
	envs, _, _ := unstructuredNestedSlice(app, "spec", "environments")
	for _, e := range envs {
		em, ok := e.(map[string]interface{})
		if !ok {
			continue
		}
		if name, _ := em["name"].(string); name != env {
			continue
		}
		ingCfg, _ := em["ingress"].(map[string]interface{})
		if ingCfg != nil {
			if raw, present := ingCfg["middlewares"]; present {
				return toStringSlice(raw), false
			}
		}
		break
	}

	if ing, ok := app["spec"].(map[string]interface{}); ok {
		if ingCfg, ok := ing["ingress"].(map[string]interface{}); ok {
			return toStringSlice(ingCfg["middlewares"]), true
		}
	}
	return nil, true
}

func toStringSlice(raw interface{}) []string {
	// Already a []string when it came from a typed request rather than from unstructured
	// content, which is where the []interface{} shape comes from.
	if direct, ok := raw.([]string); ok {
		return direct
	}
	items, ok := raw.([]interface{})
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func firstDuplicate(items []string) string {
	seen := map[string]bool{}
	for _, item := range items {
		if seen[item] {
			return item
		}
		seen[item] = true
	}
	return ""
}

func validateMiddlewarePayload(req middlewareRequest) error {
	if !middlewareTypes[req.Type] {
		valid := make([]string, 0, len(middlewareTypes))
		for t := range middlewareTypes {
			valid = append(valid, t)
		}
		sort.Strings(valid)
		return fmt.Errorf("type must be one of: %s", strings.Join(valid, ", "))
	}

	// compress is the one type whose empty configuration is complete -- Traefik's
	// defaults compress sensibly -- so it is the one type that may arrive with no body.
	if len(req.Config) == 0 && req.Type != "compress" {
		return fmt.Errorf("a %s middleware needs a configuration", req.Type)
	}

	if req.Type == "raw" && len(req.Config) != 1 {
		return fmt.Errorf("a raw middleware must name exactly one Traefik middleware type, found %d", len(req.Config))
	}
	if req.Type == "rateLimit" {
		return validateRateLimit(req.Config)
	}
	if req.Type == "basicAuth" {
		// Two ways to configure it: enter usernames and passwords, which Vesta hashes and
		// stores in a Secret it owns, or name a Secret you manage yourself. Credentials
		// pass through the request but are never written to the middleware -- a CRD is
		// readable by anyone with get on the type, so plaintext there would be a leak
		// regardless of how it arrived.
		users, hasUsers := req.Config["users"]
		secretName, _ := req.Config["secretName"].(string)

		if !hasUsers && strings.TrimSpace(secretName) == "" {
			return fmt.Errorf("basicAuth needs either a list of users or the name of a Secret you manage")
		}
		if hasUsers && strings.TrimSpace(secretName) != "" {
			// Silently preferring one would make the other look applied when it is not.
			return fmt.Errorf("set either users or secretName, not both")
		}
		if managed, set := req.Config["managedSecret"]; set && managed != false && !hasUsers {
			// The operator copies a managed Secret out of Vesta's own namespace, so a
			// caller who could set this could ask for the platform's keys.
			return fmt.Errorf("managedSecret is set by Vesta: send users to have it manage the credentials, leaving a password blank to keep it")
		}
		if hasUsers {
			if _, ok := users.([]interface{}); !ok {
				return fmt.Errorf("users must be a list of {username, password} objects")
			}
		}
	}
	return nil
}

// validateRateLimit catches what would otherwise be stored and limit nothing. Kubernetes
// drops fields it does not know, so a misspelt one vanishes without an error.
func validateRateLimit(config map[string]interface{}) error {
	if key := unknownKey(config, "average", "burst", "period", "sourceCriterion"); key != "" {
		return fmt.Errorf("rateLimit has no field %q; use average, burst, period or sourceCriterion", key)
	}
	average, ok := wholeNumber(config["average"])
	if !ok || average < 1 {
		return fmt.Errorf("average must be a whole number, 1 or more: without it nothing is limited")
	}
	if raw, set := config["burst"]; set {
		if burst, ok := wholeNumber(raw); !ok || burst < 0 {
			return fmt.Errorf("burst must be a whole number, 0 or more")
		}
	}
	if raw, set := config["period"]; set {
		text, _ := raw.(string)
		if period, err := time.ParseDuration(text); err != nil || period <= 0 {
			return fmt.Errorf("period must be a duration such as 1s, 30s or 1m")
		}
	}
	if raw, set := config["sourceCriterion"]; set {
		source, ok := raw.(map[string]interface{})
		if !ok || unknownKey(source, "requestHeaderName", "requestHost", "ipDepth") != "" {
			return fmt.Errorf("sourceCriterion takes requestHeaderName, requestHost or ipDepth")
		}
		if len(source) > 1 {
			return fmt.Errorf("sourceCriterion takes only one of requestHeaderName, requestHost or ipDepth")
		}
		if raw, set := source["ipDepth"]; set {
			if depth, ok := wholeNumber(raw); !ok || depth < 0 {
				return fmt.Errorf("ipDepth must be a whole number, 0 or more")
			}
		}
	}
	return nil
}

func unknownKey(config map[string]interface{}, known ...string) string {
	for key := range config {
		if !slices.Contains(known, key) {
			return key
		}
	}
	return ""
}

func wholeNumber(v interface{}) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float64:
		return int64(n), n == math.Trunc(n)
	}
	return 0, false
}

func middlewareSpecFrom(req middlewareRequest) map[string]interface{} {
	spec := map[string]interface{}{"type": req.Type}
	for key, value := range map[string]string{
		"displayName": req.DisplayName,
		"description": req.Description,
		"project":     req.Project,
		"app":         req.App,
		"environment": req.Environment,
	} {
		if value != "" {
			spec[key] = value
		}
	}

	if req.Type == "raw" {
		// The raw body is the Traefik spec itself, stored under "raw" for the operator
		// to pass through untouched.
		spec["raw"] = req.Config
	} else if len(req.Config) > 0 {
		spec[bodyFieldForType[req.Type]] = req.Config
	} else if req.Type == "compress" {
		spec["compress"] = map[string]interface{}{}
	}
	return spec
}

func middlewareToResponse(obj *unstructured.Unstructured) map[string]interface{} {
	name, _, _ := unstructured.NestedString(obj.Object, "metadata", "name")
	spec, _ := obj.Object["spec"].(map[string]interface{})
	status, _ := obj.Object["status"].(map[string]interface{})
	if spec == nil {
		spec = map[string]interface{}{}
	}

	mwType, _ := spec["type"].(string)
	config := map[string]interface{}{}
	if field, ok := bodyFieldForType[mwType]; ok {
		if body, ok := spec[field].(map[string]interface{}); ok {
			config = body
		}
	}

	out := map[string]interface{}{
		"name":         name,
		"type":         mwType,
		"displayName":  spec["displayName"],
		"description":  spec["description"],
		"project":      spec["project"],
		"app":          spec["app"],
		"environment":  spec["environment"],
		"config":       config,
		"canEdit":      true,
		"ready":        false,
		"reason":       "",
		"appliedCount": 0,
	}
	if status != nil {
		out["ready"], _ = status["ready"].(bool)
		out["reason"], _ = status["reason"].(string)
		if count, ok := status["appliedCount"].(int64); ok {
			out["appliedCount"] = count
		}
		out["appliedNamespaces"] = status["appliedNamespaces"]
	}
	return out
}

// prepareBasicAuth converts submitted credentials into a Secret that Vesta owns and a
// config that names it. The returned config carries no passwords: what reaches the CRD is
// a secret name, the usernames, and the managed flag.
func (h *Handler) prepareBasicAuth(c *gin.Context, name string, config map[string]interface{}) (map[string]interface{}, error) {
	raw, hasUsers := config["users"]
	if !hasUsers {
		// A Secret the caller manages. Nothing to hash, nothing to own.
		secretName, _ := config["secretName"].(string)
		out := map[string]interface{}{"secretName": strings.TrimSpace(secretName)}
		copyBasicAuthOptions(out, config)
		return out, nil
	}

	entries, _ := raw.([]interface{})
	users := make([]basicAuthUser, 0, len(entries))
	for _, entry := range entries {
		fields, ok := entry.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("users must be a list of {username, password} objects")
		}
		username, _ := fields["username"].(string)
		password, _ := fields["password"].(string)
		users = append(users, basicAuthUser{Username: username, Password: password})
	}

	// An edit may resubmit existing users with a blank password, meaning "leave this one
	// alone". Those keep the hash already stored; only the rest are hashed afresh.
	existing, err := h.existingCredentialUsers(c.Request.Context(), name)
	if err != nil {
		return nil, fmt.Errorf("reading existing credentials: %w", err)
	}
	kept, needHashing, err := mergeCredentials(users, existing)
	if err != nil {
		return nil, err
	}
	if err := validateBasicAuthUsers(needHashing); err != nil && len(kept) == 0 {
		return nil, err
	}
	for _, user := range needHashing {
		if err := validateBasicAuthUsers([]basicAuthUser{user}); err != nil {
			return nil, err
		}
	}

	if err := h.writeCredentialsSecretMerging(c.Request.Context(), name, kept, needHashing); err != nil {
		return nil, err
	}

	usernames := make([]string, 0, len(users))
	for _, user := range users {
		usernames = append(usernames, strings.TrimSpace(user.Username))
	}
	return basicAuthConfigFor(name, usernames, config), nil
}

// basicAuthConfigFor builds the config that reaches the CRD. It is constructed key by key
// rather than copied from the request, so no field of the submitted config can reach the
// stored resource unless it is named here -- which is what keeps a password out of a CRD
// that anyone with get on the type can read, whatever the caller put in the body.
func basicAuthConfigFor(middlewareName string, usernames []string, submitted map[string]interface{}) map[string]interface{} {
	names := make([]interface{}, 0, len(usernames))
	for _, username := range usernames {
		names = append(names, username)
	}

	out := map[string]interface{}{
		"secretName":    credentialsSecretName(middlewareName),
		"managedSecret": true,
		"users":         names,
	}
	copyBasicAuthOptions(out, submitted)
	return out
}

// copyBasicAuthOptions carries over the settings a caller may choose, whoever manages the
// credentials.
func copyBasicAuthOptions(out, submitted map[string]interface{}) {
	if realm, ok := submitted["realm"].(string); ok && realm != "" {
		out["realm"] = realm
	}
	if removeHeader, ok := submitted["removeHeader"].(bool); ok && removeHeader {
		out["removeHeader"] = true
	}
}

// resolveRawConfig folds a pasted YAML or JSON middleware into Config, so everything
// downstream sees one shape regardless of how it arrived.
func (r *middlewareRequest) resolveRawConfig() error {
	if strings.TrimSpace(r.ConfigRaw) == "" {
		return nil
	}
	if r.Type != "raw" {
		return fmt.Errorf("configRaw is only accepted for type \"raw\"; a %s middleware is configured field by field", r.Type)
	}

	parsed, err := parseRawMiddleware(r.ConfigRaw)
	if err != nil {
		return err
	}
	r.Config = parsed
	return nil
}
