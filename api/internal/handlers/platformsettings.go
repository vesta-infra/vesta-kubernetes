package handlers

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	quantity "k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
)

// What every app starts from: hostnames, ingress, registry credentials and sizes. They live
// on the VestaConfig, where the chart's values put them, and were settable nowhere else.

type podSize struct {
	Name        string `json:"name"`
	CPU         string `json:"cpu"`
	Memory      string `json:"memory"`
	CPULimit    string `json:"cpuLimit"`
	MemoryLimit string `json:"memoryLimit"`
}

type ingressClass struct {
	Name    string `json:"name"`
	Default bool   `json:"default"`
}

func (h *Handler) ingressClasses(ctx context.Context) ([]ingressClass, error) {
	list, err := h.K8s.ListResources(ctx, k8s.IngressClassGVR, "", "")
	if err != nil {
		return nil, err
	}
	out := []ingressClass{}
	for _, item := range list.Items {
		out = append(out, ingressClass{item.GetName(), item.GetAnnotations()["ingressclass.kubernetes.io/is-default-class"] == "true"})
	}
	return out, nil
}

func pullSecretsIn(spec map[string]interface{}) []string {
	refs, _, _ := unstructured.NestedSlice(spec, "registry", "globalImagePullSecrets")
	out := []string{}
	for _, r := range refs {
		if m, ok := r.(map[string]interface{}); ok {
			if name := getNestedString(m, "name"); name != "" {
				out = append(out, name)
			}
		}
	}
	return out
}

// GetPlatformSettings returns the defaults apps get, and what can be chosen for them.
func (h *Handler) GetPlatformSettings(c *gin.Context) {
	ctx := c.Request.Context()
	cfg, err := h.vestaConfig(ctx)
	if err != nil {
		respondConfigError(c, err)
		return
	}
	spec, _, _ := unstructuredNestedMap(cfg.Object, "spec")
	redirect := getNestedString(spec, "httpsRedirect")
	if redirect == "" {
		redirect = "middleware"
	}
	classes, err := h.ingressClasses(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	apps, err := h.K8s.ListResources(ctx, k8s.VestaAppGVR, vestaSystemNS, "")
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"domain":              getNestedString(spec, "domain"),
		"domainTemplate":      getNestedString(spec, "domainTemplate"),
		"ingressClassName":    getNestedString(spec, "ingressClassName"),
		"httpsRedirect":       redirect,
		"registryCredentials": pullSecretsIn(spec),
		"prometheusUrl":       getNestedString(spec, "prometheusUrl"),
		"ingressClasses":      classes,
		"generatedHostnames":  appsWithoutOwnHostname(apps.Items),
	})
}

// appsWithoutOwnHostname lists the "app (environment)" pairs a hostname pattern applies to:
// those with an ingress and no domain set on the environment. A domain set for the whole app
// does not exempt it, because the operator looks at the pattern first.
func appsWithoutOwnHostname(apps []unstructured.Unstructured) []string {
	out := []string{}
	for i := range apps {
		spec, _, _ := unstructuredNestedMap(apps[i].Object, "spec")
		appIngress, _, _ := unstructuredNestedMap(spec, "ingress")
		envs, _ := spec["environments"].([]interface{})
		for _, e := range envs {
			env, _ := e.(map[string]interface{})
			name := getNestedString(env, "name")
			ingress, _, _ := unstructuredNestedMap(env, "ingress")
			if name == "" || (appIngress == nil && ingress == nil) {
				continue
			}
			domains, _ := ingress["domains"].([]interface{})
			if len(domains) == 0 && getNestedString(ingress, "domain") == "" {
				out = append(out, fmt.Sprintf("%s (%s)", apps[i].GetName(), name))
			}
		}
	}
	slices.Sort(out)
	return out
}

// SetPlatformSettings saves the fields that are given.
func (h *Handler) SetPlatformSettings(c *gin.Context) {
	var req struct {
		Domain              *string    `json:"domain"`
		DomainTemplate      *string    `json:"domainTemplate"`
		IngressClassName    *string    `json:"ingressClassName"`
		HTTPSRedirect       *string    `json:"httpsRedirect"`
		RegistryCredentials *[]string  `json:"registryCredentials"`
		PrometheusURL       *string    `json:"prometheusUrl"`
		PodSizes            *[]podSize `json:"podSizes"`
	}
	refuse := func(code int, format string, args ...interface{}) {
		c.JSON(code, models.ErrorResponse{Code: code, Message: fmt.Sprintf(format, args...)})
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		refuse(http.StatusBadRequest, "%v", err)
		return
	}
	ctx := c.Request.Context()
	cfg, err := h.vestaConfig(ctx)
	if err != nil {
		respondConfigError(c, err)
		return
	}
	current, _, _ := unstructuredNestedMap(cfg.Object, "spec")

	patch := map[string]interface{}{}
	var fields []string
	// put stores a value, or removes the field when it is empty.
	put := func(field, value string) {
		patch[field] = value
		if value == "" {
			patch[field] = nil
		}
		fields = append(fields, field)
	}

	domain := getNestedString(current, "domain")
	if req.Domain != nil {
		domain = strings.ToLower(strings.TrimSpace(*req.Domain))
		if !hostPattern.MatchString(domain) {
			refuse(http.StatusBadRequest, "%q is not a valid domain", domain)
			return
		}
		put("domain", domain)
	}
	if req.DomainTemplate != nil {
		template := strings.ToLower(strings.TrimSpace(*req.DomainTemplate))
		if err := checkDomainTemplate(template, domain); err != nil {
			refuse(http.StatusBadRequest, "%v", err)
			return
		}
		put("domainTemplate", template)
	}
	if req.IngressClassName != nil {
		name := strings.TrimSpace(*req.IngressClassName)
		if err := h.checkIngressClass(ctx, name); err != nil {
			refuse(http.StatusBadRequest, "%v", err)
			return
		}
		put("ingressClassName", name)
	}
	if req.HTTPSRedirect != nil {
		if *req.HTTPSRedirect != "middleware" && *req.HTTPSRedirect != "none" {
			refuse(http.StatusBadRequest, "httpsRedirect must be middleware or none")
			return
		}
		put("httpsRedirect", *req.HTTPSRedirect)
	}
	if req.PrometheusURL != nil {
		address := strings.TrimRight(strings.TrimSpace(*req.PrometheusURL), "/")
		if u, err := url.Parse(address); address != "" && (err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "") {
			refuse(http.StatusBadRequest, "%q must look like http://prometheus.monitoring:9090", address)
			return
		}
		put("prometheusUrl", address)
	}
	if req.RegistryCredentials != nil {
		refs, err := h.sharedCredentials(c, *req.RegistryCredentials, pullSecretsIn(current))
		if err != nil {
			refuse(http.StatusBadRequest, "%v", err)
			return
		}
		patch["registry"] = map[string]interface{}{"globalImagePullSecrets": refs}
		fields = append(fields, "globalImagePullSecrets")
	}
	if req.PodSizes != nil {
		sizes, err := cleanPodSizes(*req.PodSizes)
		if err != nil {
			refuse(http.StatusBadRequest, "%v", err)
			return
		}
		users, err := h.podSizeUsers(ctx)
		if err != nil {
			refuse(http.StatusInternalServerError, "%v", err)
			return
		}
		for _, name := range sortedKeys(users) {
			if slices.ContainsFunc(*req.PodSizes, func(s podSize) bool { return s.Name == name }) || !h.podSizeOffered(current, name) {
				continue
			}
			// Without its size an app would silently get the smallest one.
			refuse(http.StatusConflict, "size %s is used by %s: move them to another size first", name, users[name])
			return
		}
		patch["podSizeList"] = sizes
		fields = append(fields, "podSizeList")
	}
	if len(fields) == 0 {
		refuse(http.StatusBadRequest, "nothing to set")
		return
	}

	if err := h.patchVestaConfig(ctx, patch, fields...); err != nil {
		respondConfigError(c, err)
		return
	}
	h.auditLog(c, "set_platform_settings", "platform", "platform", "", "", "", patch)
	c.JSON(http.StatusOK, gin.H{"status": "saved"})
}

// checkDomainTemplate requires a pattern that gives every app and environment a name of its
// own: two that share one would fight over the same address.
func checkDomainTemplate(template, domain string) error {
	if template == "" {
		return nil
	}
	if !strings.Contains(template, "{{app}}") || !strings.Contains(template, "{{env}}") {
		return fmt.Errorf("the hostname pattern needs both {{app}} and {{env}}, or two apps could get the same hostname")
	}
	host := strings.NewReplacer("{{app}}", "app", "{{env}}", "env", "{{domain}}", domain).Replace(template)
	if !hostPattern.MatchString(host) {
		return fmt.Errorf("the hostname pattern gives %q, which is not a valid hostname", host)
	}
	return nil
}

func (h *Handler) checkIngressClass(ctx context.Context, name string) error {
	if name == "" {
		return nil
	}
	classes, err := h.ingressClasses(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(classes, func(k ingressClass) bool { return k.Name == name }) {
		return fmt.Errorf("the cluster has no ingress class called %q", name)
	}
	return nil
}

// sharedCredentials checks the registry credentials every app is to get. One kept for a
// single project must not be handed to all of them.
func (h *Handler) sharedCredentials(c *gin.Context, names, current []string) ([]interface{}, error) {
	refs := []interface{}{}
	for _, name := range names {
		// One set by the chart may be a plain Secret that Vesta knows nothing about.
		if !slices.Contains(current, name) {
			o, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaSecretGVR, vestaSystemNS, name)
			if err != nil || !isRegistrySecret(o) {
				return nil, fmt.Errorf("no registry credential called %q", name)
			}
			spec, _, _ := unstructuredNestedMap(o.Object, "spec")
			if scope, _ := h.secretScopeOf(c, spec); scope == SecretScopeProject {
				return nil, fmt.Errorf("%s belongs to one project, so it cannot be given to every app", name)
			}
		}
		refs = append(refs, map[string]interface{}{"name": name})
	}
	return refs, nil
}

var podSizeName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

func cleanPodSizes(in []podSize) ([]interface{}, error) {
	if len(in) == 0 {
		return nil, fmt.Errorf("keep at least one size")
	}
	seen := map[string]bool{}
	out := make([]interface{}, 0, len(in))
	for _, s := range in {
		if !podSizeName.MatchString(s.Name) {
			return nil, fmt.Errorf("size name %q may have lowercase letters, digits and dashes", s.Name)
		}
		if seen[s.Name] {
			return nil, fmt.Errorf("there are two sizes called %s", s.Name)
		}
		seen[s.Name] = true
		for _, pair := range [][3]string{{"CPU", s.CPU, s.CPULimit}, {"memory", s.Memory, s.MemoryLimit}} {
			request, err := quantity.ParseQuantity(pair[1])
			limit, err2 := quantity.ParseQuantity(pair[2])
			if err != nil || err2 != nil || request.Sign() <= 0 {
				return nil, fmt.Errorf("size %s: %s must be amounts such as 250m or 512Mi", s.Name, pair[0])
			}
			if limit.Cmp(request) < 0 {
				return nil, fmt.Errorf("size %s: the %s limit is below what it reserves", s.Name, pair[0])
			}
		}
		// 512 instead of 512Mi is half a kilobyte, and no container starts in that.
		if memory := quantity.MustParse(s.Memory); memory.Value() < 4<<20 {
			return nil, fmt.Errorf("size %s: %s of memory is too little to start anything; did you mean %sMi?", s.Name, s.Memory, s.Memory)
		}
		out = append(out, map[string]interface{}{
			"name":     s.Name,
			"requests": map[string]interface{}{"cpu": s.CPU, "memory": s.Memory},
			"limits":   map[string]interface{}{"cpu": s.CPULimit, "memory": s.MemoryLimit},
		})
	}
	return out, nil
}

// podSizeOffered reports whether a size is on the current list, so that an app already on
// one that is gone does not block every later change.
func (h *Handler) podSizeOffered(spec map[string]interface{}, name string) bool {
	list, _ := spec["podSizeList"].([]interface{})
	if len(list) == 0 {
		return slices.ContainsFunc(defaultPodSizes, func(s map[string]interface{}) bool { return s["name"] == name })
	}
	return slices.ContainsFunc(list, func(s interface{}) bool {
		m, _ := s.(map[string]interface{})
		return getNestedString(m, "name") == name
	})
}

// podSizeUsers maps each size in use to the apps and add-ons using it.
func (h *Handler) podSizeUsers(ctx context.Context) (map[string]string, error) {
	names := map[string][]string{}
	add := func(size, who string) {
		if size != "" && !slices.Contains(names[size], who) {
			names[size] = append(names[size], who)
		}
	}
	apps, err := h.K8s.ListResources(ctx, k8s.VestaAppGVR, vestaSystemNS, "")
	if err != nil {
		return nil, err
	}
	for _, app := range apps.Items {
		size, _, _ := unstructured.NestedString(app.Object, "spec", "resources", "size")
		add(size, app.GetName())
		envs, _, _ := unstructured.NestedSlice(app.Object, "spec", "environments")
		for _, e := range envs {
			env, _ := e.(map[string]interface{})
			size, _, _ := unstructured.NestedString(env, "resources", "size")
			add(size, app.GetName())
		}
	}
	addons, err := h.K8s.ListResources(ctx, k8s.VestaAddonGVR, "", "")
	if err != nil {
		return nil, err
	}
	for _, addon := range addons.Items {
		size, _, _ := unstructured.NestedString(addon.Object, "spec", "size")
		add(size, "add-on "+addon.GetName())
	}
	out := map[string]string{}
	for size, who := range names {
		out[size] = strings.Join(who, ", ")
	}
	return out, nil
}
