package handlers

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/rbac"
)

// drainTypes are the destinations the operator knows how to render. Listed here as well as
// in the CRD enum so a bad type is rejected with a message naming the valid ones, rather
// than as a schema error the UI cannot render usefully.
var drainTypes = map[string]bool{
	"http": true, "loki": true, "syslog": true,
	"elasticsearch": true, "datadog": true, "s3": true, "openobserve": true,
	"forward": true,
}

// credentialInput is one thing a user types: a Secret key, and the config field whose
// presence tells the renderer a credential exists.
//
// Keyed by Secret key rather than by config field because a pair used to arrive as one
// colon-joined string -- "email:password" -- which nobody could be expected to guess from a
// form. Two keys mean two labelled inputs and no splitting anywhere.
type credentialInput struct {
	// SecretKey is also the environment-variable suffix. The operator mounts every key in
	// a drain's Secret as VESTA_DRAIN_<NAME>_<KEY>, and the generated config references
	// exactly that, so this name appearing in both places is what makes a credential
	// resolve at all.
	SecretKey string
	// ConfigField is set on the resource when this key is present, recording that a
	// credential exists without recording the credential.
	ConfigField string
	// Primary marks the key whose presence sets ConfigField, for fields spanning two keys.
	Primary bool
}

var credentialInputs = map[string][]credentialInput{
	"http": {
		{SecretKey: "AUTH", ConfigField: "authHeader", Primary: true},
	},
	"loki": {
		{SecretKey: "USER", ConfigField: "basicAuth", Primary: true},
		{SecretKey: "PASSWORD", ConfigField: "basicAuth"},
	},
	"elasticsearch": {
		{SecretKey: "USER", ConfigField: "basicAuth", Primary: true},
		{SecretKey: "PASSWORD", ConfigField: "basicAuth"},
		{SecretKey: "CLOUD_ID", ConfigField: "cloudId", Primary: true},
	},
	"datadog": {
		{SecretKey: "API_KEY", ConfigField: "apiKey", Primary: true},
	},
	"s3": {
		{SecretKey: "AWS_ACCESS_KEY_ID", ConfigField: "credentials", Primary: true},
		{SecretKey: "AWS_SECRET_ACCESS_KEY", ConfigField: "credentials"},
	},
	"openobserve": {
		{SecretKey: "USER", ConfigField: "credentials", Primary: true},
		{SecretKey: "PASSWORD", ConfigField: "credentials"},
	},
	"forward": {
		{SecretKey: "SHARED_KEY", ConfigField: "sharedKey", Primary: true},
	},
	"syslog": {},
}

// credentialConfigFields lists the config keys that hold credential references for a type.
// They are stripped from any submitted config regardless of whether a new credential was
// given, so a caller cannot put a literal where the reference belongs.
func credentialConfigFields(drainType string) []string {
	seen := map[string]bool{}
	var out []string
	for _, input := range credentialInputs[drainType] {
		if !seen[input.ConfigField] {
			seen[input.ConfigField] = true
			out = append(out, input.ConfigField)
		}
	}
	return out
}

type logDrainRequest struct {
	Name        string                 `json:"name"`
	Type        string                 `json:"type"`
	DisplayName string                 `json:"displayName"`
	Description string                 `json:"description"`
	Enabled     *bool                  `json:"enabled"`
	Project     string                 `json:"project"`
	Projects    []string               `json:"projects"`
	App         string                 `json:"app"`
	Environment string                 `json:"environment"`
	ExcludeApps []string               `json:"excludeApps"`
	Config      map[string]interface{} `json:"config"`
	ConfigRaw   string                 `json:"configRaw"`

	// Credentials are write-only and never returned. Keyed by the credential field name,
	// e.g. {"apiKey": "dd-..."} or {"basicAuth": "user:password"}.
	Credentials map[string]string `json:"credentials"`
}

func (h *Handler) ListLogDrains(c *gin.Context) {
	list, err := h.K8s.ListResources(c.Request.Context(), k8s.VestaLogDrainGVR, vestaSystemNS, "")
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "failed to list log drains: " + err.Error()})
		return
	}

	project := c.Query("project")
	out := make([]map[string]interface{}, 0, len(list.Items))
	for i := range list.Items {
		item, visible := h.drainFor(c, &list.Items[i])
		if !visible {
			continue
		}
		if project != "" && !drainCoversProject(item, project) {
			continue
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		return fmt.Sprint(out[i]["name"]) < fmt.Sprint(out[j]["name"])
	})
	c.JSON(http.StatusOK, gin.H{"drains": out})
}

func (h *Handler) GetLogDrain(c *gin.Context) {
	obj, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaLogDrainGVR, vestaSystemNS, c.Param("name"))
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "log drain not found"})
		return
	}
	item, visible := h.drainFor(c, obj)
	if !visible {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "log drain not found"})
		return
	}
	c.JSON(http.StatusOK, item)
}

// Who may do what with a log drain.
//
// The routes name a drain and not whose logs it sends, so no gate on them can check it. A
// drain copies logs to a server its author chooses: setting one up takes write access
// everywhere it reads from.

// drainScope is the projects a drain covers, none meaning all of them, and the environment
// it is limited to. Read from a spec as stored, so it is what the operator will act on.
func drainScope(spec map[string]interface{}) (projects []string, environment string) {
	if single := getNestedString(spec, "project"); single != "" {
		projects = append(projects, single)
	}
	return append(projects, toStringSlice(spec["projects"])...), getNestedString(spec, "environment")
}

func (h *Handler) checkDrain(c *gin.Context, spec map[string]interface{}) error {
	projects, environment := drainScope(spec)
	// Nobody is a member of "every project", so with roles enforced this leaves admins.
	if len(projects) == 0 && !h.roleAllowsIn(c, "", "", rbac.ActionWrite) {
		return errRefused{http.StatusForbidden, "a log drain with no project sends the logs of every project, which takes an administrator: choose a project"}
	}
	for _, project := range projects {
		if environment != "" {
			if err := h.checkEnvironments(c, project, []string{environment}, rbac.ActionWrite); err != nil {
				return err
			}
			continue
		}
		// The project as well as its environments, since it covers ones added later.
		if !h.roleAllowsIn(c, project, "", rbac.ActionWrite) {
			return errRefused{http.StatusForbidden, "insufficient permissions: this needs " + rbac.RequiredRole(rbac.ActionWrite) + " on " + project}
		}
		if err := h.checkEnvironments(c, project, nil, rbac.ActionWrite); err != nil {
			return err
		}
	}
	return nil
}

// checkDrainNames makes sure a new scope names things that exist. They become part of the
// pattern that decides whose logs are sent, where * would mean anybody's.
func (h *Handler) checkDrainNames(c *gin.Context, spec map[string]interface{}) error {
	projects, environment := drainScope(spec)
	for _, project := range projects {
		record, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaProjectGVR, vestaSystemNS, project)
		if apierrors.IsNotFound(err) {
			return errRefused{http.StatusBadRequest, fmt.Sprintf("there is no project called %q", project)}
		}
		if err != nil {
			return err
		}
		projectSpec, _, _ := unstructuredNestedMap(record.Object, "spec")
		if environment != "" && !slices.Contains(specEnvironmentNames(projectSpec), environment) {
			return errRefused{http.StatusBadRequest, fmt.Sprintf("%s has no environment called %q", project, environment)}
		}
	}
	if app := getNestedString(spec, "app"); app != "" && !dnsName.MatchString(app) {
		return errRefused{http.StatusBadRequest, fmt.Sprintf("%q is not the name of an app", app)}
	}
	return nil
}

// drainFor is a drain as the caller may see it, and whether they may at all. One that covers
// every project concerns everybody. The settings are only for those who may change them: a
// URL or a header can hold a token.
func (h *Handler) drainFor(c *gin.Context, obj *unstructured.Unstructured) (map[string]interface{}, bool) {
	item := logDrainToResponse(obj)
	spec, _, _ := unstructuredNestedMap(obj.Object, "spec")
	canEdit := h.checkDrain(c, spec) == nil
	if canEdit {
		return item, true
	}
	item["canEdit"] = false
	item["config"] = map[string]interface{}{}

	projects, environment := drainScope(spec)
	for _, project := range projects {
		if h.roleAllowsIn(c, project, environment, rbac.ActionRead) {
			return item, true
		}
	}
	return item, len(projects) == 0
}

// existingDrain finds the drain a change is for, answering the request itself when there is
// none or the caller may not change it.
func (h *Handler) existingDrain(c *gin.Context) (*unstructured.Unstructured, bool) {
	obj, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaLogDrainGVR, vestaSystemNS, c.Param("name"))
	if err != nil && !apierrors.IsNotFound(err) {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return nil, false
	}
	if err == nil {
		if _, visible := h.drainFor(c, obj); visible {
			spec, _, _ := unstructuredNestedMap(obj.Object, "spec")
			return obj, !refusedWith(c, h.checkDrain(c, spec))
		}
	}
	c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "log drain not found"})
	return nil, false
}

// limitToAppsProject gives a drain for one app that app's project. App names are unique, but
// one can be used again elsewhere, and the drain would follow the name.
func (h *Handler) limitToAppsProject(ctx context.Context, req *logDrainRequest) {
	if projects, _ := drainScope(logDrainSpecFrom(*req)); req.App == "" || len(projects) > 0 {
		return
	}
	if app, err := h.K8s.GetResource(ctx, k8s.VestaAppGVR, vestaSystemNS, req.App); err == nil {
		spec, _, _ := unstructuredNestedMap(app.Object, "spec")
		req.Project = getNestedString(spec, "project")
	}
}

func (h *Handler) CreateLogDrain(c *gin.Context) {
	var req logDrainRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "invalid request body: " + err.Error()})
		return
	}
	if err := req.resolveRaw(); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	req.Name = strings.TrimSpace(req.Name)
	if !dnsName.MatchString(req.Name) || len(req.Name) > 253 {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400,
			Message: "name must be lowercase letters, digits and dashes, starting and ending with a letter or digit"})
		return
	}
	if strings.Contains(req.Name, "--") {
		// The collector gets credentials under the drain's name, where "a--b" and "a-b" are
		// the same: one of them would be sent the other's.
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "name cannot have two dashes in a row"})
		return
	}
	if err := validateLogDrain(req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	h.limitToAppsProject(c.Request.Context(), &req)
	if refusedWith(c, h.checkDrain(c, logDrainSpecFrom(req))) || refusedWith(c, h.checkDrainNames(c, logDrainSpecFrom(req))) {
		return
	}

	if _, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaLogDrainGVR, vestaSystemNS, req.Name); err == nil {
		c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409, Message: "a log drain with that name already exists"})
		return
	}

	// Left behind by an earlier drain of this name, perhaps somebody else's. Storing keeps
	// what is there, which would send it to this drain's server.
	if err := h.deleteDrainSecret(c.Request.Context(), req.Name); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "failed to remove old credentials: " + err.Error()})
		return
	}

	config, err := h.storeDrainCredentials(c.Request.Context(), req)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	req.Config = config

	obj := map[string]interface{}{
		"apiVersion": "kubernetes.getvesta.sh/v1alpha1",
		"kind":       "VestaLogDrain",
		"metadata": map[string]interface{}{
			"name": req.Name, "namespace": vestaSystemNS,
		},
		"spec": logDrainSpecFrom(req),
	}

	created, err := h.K8s.CreateResource(c.Request.Context(), k8s.VestaLogDrainGVR, vestaSystemNS, obj)
	if err != nil {
		// The Secret was written first, so a failure here would otherwise strand
		// credentials for a drain that does not exist.
		_ = h.deleteDrainSecret(c.Request.Context(), req.Name)
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "failed to create log drain: " + err.Error()})
		return
	}
	c.JSON(http.StatusCreated, logDrainToResponse(created))
}

func (h *Handler) UpdateLogDrain(c *gin.Context) {
	name := c.Param("name")

	var req logDrainRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "invalid request body: " + err.Error()})
		return
	}
	req.Name = name
	if err := req.resolveRaw(); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	if err := validateLogDrain(req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	// Both what it sends now and what it would send.
	obj, ok := h.existingDrain(c)
	if !ok {
		return
	}
	h.limitToAppsProject(c.Request.Context(), &req)
	if refusedWith(c, h.checkDrain(c, logDrainSpecFrom(req))) || refusedWith(c, h.checkDrainNames(c, logDrainSpecFrom(req))) {
		return
	}

	config, err := h.storeDrainCredentials(c.Request.Context(), req)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	req.Config = config

	obj.Object["spec"] = logDrainSpecFrom(req)
	updated, err := h.K8s.UpdateResource(c.Request.Context(), k8s.VestaLogDrainGVR, vestaSystemNS, obj)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "failed to update log drain: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, logDrainToResponse(updated))
}

func (h *Handler) DeleteLogDrain(c *gin.Context) {
	name := c.Param("name")
	if _, ok := h.existingDrain(c); !ok {
		return
	}
	if err := h.K8s.DeleteResource(c.Request.Context(), k8s.VestaLogDrainGVR, vestaSystemNS, name); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "failed to delete log drain: " + err.Error()})
		return
	}
	if err := h.deleteDrainSecret(c.Request.Context(), name); err != nil {
		c.JSON(http.StatusOK, gin.H{
			"message": "log drain deleted, but its credentials secret could not be removed: " + err.Error(),
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "log drain deleted"})
}

// storeDrainCredentials writes submitted credentials to a Secret and replaces them in the
// config with references. Returns the config that is safe to store on the resource.
func (h *Handler) storeDrainCredentials(ctx context.Context, req logDrainRequest) (map[string]interface{}, error) {
	config := map[string]interface{}{}
	for key, value := range req.Config {
		config[key] = value
	}
	for _, field := range credentialConfigFields(req.Type) {
		delete(config, field)
	}

	inputs := credentialInputs[req.Type]
	data := map[string][]byte{}
	for _, input := range inputs {
		value, submitted := req.Credentials[input.SecretKey]
		if !submitted || strings.TrimSpace(value) == "" {
			continue
		}
		data[input.SecretKey] = []byte(value)
	}

	existing, readErr := h.K8s.Clientset.CoreV1().Secrets(vestaSystemNS).
		Get(ctx, drainSecretName(req.Name), metav1.GetOptions{})

	// Nothing new submitted: keep the stored Secret and re-derive the references from the
	// keys it holds. This is what lets an edit save without retyping a credential that
	// cannot be read back.
	if len(data) == 0 {
		if readErr == nil {
			for _, input := range inputs {
				if _, present := existing.Data[input.SecretKey]; present && input.Primary {
					config[input.ConfigField] = map[string]interface{}{
						"name": drainSecretName(req.Name), "key": input.SecretKey,
					}
				}
			}
		}
		return config, nil
	}

	// A partly-resubmitted credential must not drop the half that was not retyped:
	// changing only the password would otherwise leave the drain with no username.
	if readErr == nil {
		for key, value := range existing.Data {
			if _, replaced := data[key]; !replaced {
				data[key] = value
			}
		}
	}

	for _, input := range inputs {
		if _, present := data[input.SecretKey]; present && input.Primary {
			config[input.ConfigField] = map[string]interface{}{
				"name": drainSecretName(req.Name), "key": input.SecretKey,
			}
		}
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      drainSecretName(req.Name),
			Namespace: vestaSystemNS,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by":     "vesta-api",
				"kubernetes.getvesta.sh/log-drain": req.Name,
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}

	secrets := h.K8s.Clientset.CoreV1().Secrets(vestaSystemNS)
	if _, err := secrets.Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return nil, fmt.Errorf("storing drain credentials: %w", err)
		}
		if _, err := secrets.Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
			return nil, fmt.Errorf("updating drain credentials: %w", err)
		}
	}
	return config, nil
}

func (h *Handler) deleteDrainSecret(ctx context.Context, drainName string) error {
	err := h.K8s.Clientset.CoreV1().Secrets(vestaSystemNS).
		Delete(ctx, drainSecretName(drainName), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

func drainSecretName(drainName string) string {
	return "vld-" + drainName + "-credentials"
}

func (r *logDrainRequest) resolveRaw() error {
	if strings.TrimSpace(r.ConfigRaw) == "" {
		return nil
	}
	// Reuses the middleware parser: YAML or JSON, and a whole manifest or a bare body.
	parsed, err := parseRawMiddleware(r.ConfigRaw)
	if err != nil {
		return err
	}
	r.Config = parsed
	return nil
}

// plainDrainText reports whether settings can go in the collector's configuration as they
// are. It is lines of "key value" shared by every drain, so a line break would add settings
// or sections of the caller's own, and ${NAME} would be replaced with any drain's credential.
func plainDrainText(v interface{}) bool {
	switch v := v.(type) {
	case string:
		return !strings.ContainsFunc(v, unicode.IsControl) && !strings.Contains(v, "${")
	case []interface{}:
		return !slices.ContainsFunc(v, func(item interface{}) bool { return !plainDrainText(item) })
	case map[string]interface{}:
		for key, item := range v {
			if !plainDrainText(key) || !plainDrainText(item) {
				return false
			}
		}
	}
	return true
}

func validateLogDrain(req logDrainRequest) error {
	if !drainTypes[req.Type] {
		valid := make([]string, 0, len(drainTypes))
		for t := range drainTypes {
			valid = append(valid, t)
		}
		sort.Strings(valid)
		return fmt.Errorf("type must be one of: %s", strings.Join(valid, ", "))
	}
	if len(req.Config) == 0 && len(req.Credentials) == 0 {
		return fmt.Errorf("a %s drain needs a configuration", req.Type)
	}

	// An environment without a project names nothing: namespaces are "<project>-<env>", so
	// there is no way to resolve which environments are meant.
	if req.Environment != "" && req.Project == "" && len(req.Projects) == 0 {
		return fmt.Errorf("environment requires a project")
	}

	if !plainDrainText(req.Config) {
		return fmt.Errorf("a setting contains a line break or ${, which is not allowed")
	}

	switch req.Type {
	case "http":
		uri, _ := req.Config["uri"].(string)
		if strings.TrimSpace(uri) == "" {
			return fmt.Errorf("an http drain needs a uri")
		}
		if !strings.HasPrefix(uri, "http://") && !strings.HasPrefix(uri, "https://") {
			return fmt.Errorf("uri must start with http:// or https://")
		}
	case "datadog":
		if strings.TrimSpace(req.Credentials["API_KEY"]) == "" {
			if _, hasRef := req.Config["apiKey"]; !hasRef {
				return fmt.Errorf("a datadog drain needs an apiKey")
			}
		}
	case "loki", "syslog", "elasticsearch":
		if host, _ := req.Config["host"].(string); strings.TrimSpace(host) == "" {
			return fmt.Errorf("a %s drain needs a host", req.Type)
		}
	case "s3":
		if bucket, _ := req.Config["bucket"].(string); strings.TrimSpace(bucket) == "" {
			return fmt.Errorf("an s3 drain needs a bucket")
		}
	case "forward":
		if host, _ := req.Config["host"].(string); strings.TrimSpace(host) == "" {
			return fmt.Errorf("a forward drain needs the host of the Fluent Bit or Fluentd to send to")
		}
	case "openobserve":
		endpoint, _ := req.Config["endpoint"].(string)
		if strings.TrimSpace(endpoint) == "" {
			return fmt.Errorf("an openobserve drain needs an endpoint")
		}
		if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
			return fmt.Errorf("endpoint must start with http:// or https://")
		}
		// The path is built from organization and stream; including one here produces a
		// URL like /api/default/vesta/_json appended to it, which 404s.
		if strings.Contains(strings.TrimPrefix(strings.TrimPrefix(endpoint, "https://"), "http://"), "/") {
			return fmt.Errorf("endpoint must be the base URL only, without a path")
		}
	}
	return nil
}

// logDrainSpecFrom builds the stored spec key by key. Nothing from the request reaches the
// resource unless it is named here, which is what keeps a credential out of a CRD whatever
// the caller sent.
func logDrainSpecFrom(req logDrainRequest) map[string]interface{} {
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

	// Separately, because the loop above is over strings. Written as []interface{} since
	// this map becomes unstructured content, and a []string there is not a type the
	// converter accepts.
	if len(req.Projects) > 0 {
		projects := make([]interface{}, 0, len(req.Projects))
		for _, p := range req.Projects {
			if p != "" {
				projects = append(projects, p)
			}
		}
		if len(projects) > 0 {
			spec["projects"] = projects
		}
	}
	if req.Enabled != nil {
		spec["enabled"] = *req.Enabled
	}
	if len(req.ExcludeApps) > 0 {
		excluded := make([]interface{}, 0, len(req.ExcludeApps))
		for _, app := range req.ExcludeApps {
			if app = strings.TrimSpace(app); app != "" {
				excluded = append(excluded, app)
			}
		}
		if len(excluded) > 0 {
			spec["excludeApps"] = excluded
		}
	}
	if len(req.Config) > 0 {
		spec[req.Type] = req.Config
	}
	return spec
}

func logDrainToResponse(obj *unstructured.Unstructured) map[string]interface{} {
	name, _, _ := unstructured.NestedString(obj.Object, "metadata", "name")
	spec, _ := obj.Object["spec"].(map[string]interface{})
	status, _ := obj.Object["status"].(map[string]interface{})
	if spec == nil {
		spec = map[string]interface{}{}
	}

	drainType, _ := spec["type"].(string)
	config := map[string]interface{}{}
	if body, ok := spec[drainType].(map[string]interface{}); ok {
		config = body
	}

	enabled := true
	if v, ok := spec["enabled"].(bool); ok {
		enabled = v
	}

	out := map[string]interface{}{
		"name":        name,
		"type":        drainType,
		"canEdit":     true,
		"displayName": spec["displayName"],
		"description": spec["description"],
		"project":     spec["project"],
		// Normalised to []string so callers get one shape whether it came from a typed
		// request or from unstructured content.
		"projects":    toStringSlice(spec["projects"]),
		"app":         spec["app"],
		"environment": spec["environment"],
		"enabled":     enabled,
		"excludeApps": toStringSlice(spec["excludeApps"]),
		// config carries secret *references*, never values -- the Secret holds those and
		// the API has no endpoint that reads them back.
		"config":           config,
		"ready":            false,
		"reason":           "",
		"recordsDelivered": int64(0),
		"errors":           int64(0),
	}
	if status != nil {
		out["ready"], _ = status["ready"].(bool)
		out["reason"], _ = status["reason"].(string)
		out["scope"], _ = status["scope"].(string)
		out["lastDeliveryAt"], _ = status["lastDeliveryAt"].(string)
		if v, ok := status["recordsDelivered"].(int64); ok {
			out["recordsDelivered"] = v
		}
		if v, ok := status["errors"].(int64); ok {
			out["errors"] = v
		}
	}
	return out
}

// drainCoversProject reports whether a drain is in scope for one project.
//
// Both forms are checked. A drain that names several projects would otherwise vanish from
// the list on every one of them: the old filter read a single field, found it empty, and
// treated the drain as platform-wide — which is the one reading that is certainly wrong for
// a drain that named projects explicitly.
func drainCoversProject(item map[string]interface{}, project string) bool {
	single, _ := item["project"].(string)
	many := toStringSlice(item["projects"])

	if single == "" && len(many) == 0 {
		return true // platform-wide
	}
	if single == project {
		return true
	}
	for _, p := range many {
		if p == project {
			return true
		}
	}
	return false
}
