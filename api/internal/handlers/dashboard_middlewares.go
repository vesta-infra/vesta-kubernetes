package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/rbac"
)

// The operator reads the first of these off the dashboard's Ingress and writes the second.
const (
	dashboardMiddlewaresAnnotation = "kubernetes.getvesta.sh/middlewares"
	dashboardAppliedAnnotation     = "kubernetes.getvesta.sh/middlewares-applied"
)

// dashboardMiddleware is one that could be put in front of the dashboard.
type dashboardMiddleware struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	DisplayName string `json:"displayName"`
	// Refusal says why it cannot be used here.
	Refusal  string   `json:"refusal"`
	Warnings []string `json:"warnings"`
	// Lockout says why adding it may shut out the person asking.
	Lockout string `json:"lockout"`
}

func dashboardMiddlewareNames(ing *unstructured.Unstructured) []string {
	out := []string{}
	if ing == nil {
		return out
	}
	for _, name := range strings.Split(ing.GetAnnotations()[dashboardMiddlewaresAnnotation], ",") {
		if name = strings.TrimSpace(name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// dashboardMiddlewaresPending reports whether the operator has yet to act on the list.
func dashboardMiddlewaresPending(ing *unstructured.Unstructured) bool {
	wanted, asked := ing.GetAnnotations()[dashboardMiddlewaresAnnotation]
	recorded, done := ing.GetAnnotations()[dashboardAppliedAnnotation]
	if !asked && !done {
		return false
	}
	var record struct {
		For string `json:"for"`
	}
	return json.Unmarshal([]byte(recorded), &record) != nil || record.For != wanted
}

// traefikKind is what a middleware is to Traefik, looking inside a raw one.
func traefikKind(spec map[string]interface{}) (string, map[string]interface{}) {
	kind := getNestedString(spec, "type")
	body, _ := spec[bodyFieldForType[kind]].(map[string]interface{})
	if kind == "raw" {
		for key, value := range body {
			inner, _ := value.(map[string]interface{})
			return key, inner
		}
	}
	return kind, body
}

// dashboardRefusal says why a middleware would break the dashboard, or "". The operator
// leaves the same ones out (dashboardUnsuitable).
func dashboardRefusal(spec map[string]interface{}) string {
	kind, _ := traefikKind(spec)
	switch strings.ToLower(kind) {
	case "basicauth", "digestauth":
		return "Password prompts use the same header as Vesta's own sign-in, so nobody could use the dashboard or the API"
	case "stripprefix", "stripprefixregex":
		return "This changes the paths Vesta relies on"
	}
	return ""
}

// ingressPeer is the address the ingress controller saw this request come from, which is
// what an allow list there checks. The dashboard's own proxy appends the controller's
// address to X-Forwarded-For, so it is the one before the last. Empty when the request did
// not come through the dashboard's domain, as with a port-forward.
//
// It only decides whether to warn, so it does not matter that a caller can make it up.
func ingressPeer(r *http.Request, dashboardHost string) string {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if !strings.EqualFold(host, dashboardHost) {
		return ""
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	if len(hops) < 2 {
		return ""
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(hops[len(hops)-2]))
	if err != nil {
		return ""
	}
	return addr.Unmap().String()
}

// lockoutRisk says why an allow list may shut out somebody at peer, or "" when it lets them in.
func lockoutRisk(spec map[string]interface{}, peer string) string {
	kind, body := traefikKind(spec)
	switch strings.ToLower(kind) {
	case "ipallowlist", "ipwhitelist":
	default:
		return ""
	}
	addr, err := netip.ParseAddr(peer)
	if _, strategy := body["ipStrategy"]; strategy || err != nil {
		return "Vesta cannot tell whether your own address is on this list. If it is not, you lose access to the dashboard."
	}
	ranges, _ := body["sourceRange"].([]interface{})
	for _, raw := range ranges {
		text, _ := raw.(string)
		text = strings.TrimSpace(text)
		if p, err := netip.ParsePrefix(text); err == nil && p.Masked().Contains(addr) {
			return ""
		}
		if a, err := netip.ParseAddr(text); err == nil && a.Unmap() == addr {
			return ""
		}
	}
	return fmt.Sprintf("You are connecting from %s, which is not on this list, so you would lose access to the dashboard.", peer)
}

func (h *Handler) describeForDashboard(mw *unstructured.Unstructured, controller, peer string) dashboardMiddleware {
	spec, _, _ := unstructured.NestedMap(mw.Object, "spec")
	out := dashboardMiddleware{Name: mw.GetName(), Type: getNestedString(spec, "type"),
		DisplayName: getNestedString(spec, "displayName"), Refusal: dashboardRefusal(spec), Warnings: []string{}}
	if out.Refusal != "" {
		return out
	}

	switch controller {
	case "traefik":
		ready, reported, _ := unstructured.NestedBool(mw.Object, "status", "ready")
		if reason, _, _ := unstructured.NestedString(mw.Object, "status", "reason"); reported && !ready && reason != "" {
			out.Refusal = "Not working: " + reason
		}
	case "nginx":
		if notice := nginxMiddlewareNotice(spec); notice != nil && !notice.Active {
			out.Refusal = notice.Message
		} else if notice != nil {
			out.Warnings = append(out.Warnings, notice.Message)
		}
	case "":
		out.Refusal = "Vesta cannot tell which ingress controller serves the dashboard; choose an ingress class above first"
	default:
		out.Refusal = "Middlewares need Traefik or NGINX as the ingress controller"
	}
	if out.Refusal != "" {
		return out
	}

	kind, body := traefikKind(spec)
	switch strings.ToLower(kind) {
	case "ipallowlist", "ipwhitelist":
		out.Warnings = append(out.Warnings, "Git webhooks and CI deploy calls to this address are blocked too, unless they come from an address on the list.")
	case "ratelimit":
		out.Warnings = append(out.Warnings, "Git webhooks and CI deploy calls to this address count towards the limit, and are refused above it.")
		if burst, _ := wholeNumber(body["burst"]); burst < 1 && controller == "traefik" {
			out.Warnings = append(out.Warnings, "No burst is set. Traefik then allows one request at a time, and the dashboard will not load properly.")
		}
	case "forwardauth":
		out.Warnings = append(out.Warnings, "Git webhooks and CI deploy calls to this address have to pass this check too.")
	}
	out.Lockout = lockoutRisk(spec, peer)
	return out
}

// dashboardController is the kind of ingress controller serving the dashboard's Ingress.
func (h *Handler) dashboardController(ctx context.Context, ing *unstructured.Unstructured) (string, error) {
	class, _, _ := unstructured.NestedString(ing.Object, "spec", "ingressClassName")
	if class == "" {
		classes, err := h.ingressClasses(ctx)
		if err != nil {
			return "", err
		}
		for _, k := range classes {
			if k.Default || len(classes) == 1 {
				class = k.Name
			}
		}
	}
	switch lower := strings.ToLower(class); {
	case lower == "":
		return "", nil
	case strings.Contains(lower, "traefik"):
		return "traefik", nil
	case strings.Contains(lower, "nginx"):
		return "nginx", nil
	}
	return "other", nil
}

// GetDashboardMiddlewares returns what is in front of the dashboard and what could be.
func (h *Handler) GetDashboardMiddlewares(c *gin.Context) {
	ctx := c.Request.Context()
	fail := func(err error) {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
	}
	ing, err := h.findUIIngress(ctx)
	if err != nil {
		fail(err)
		return
	}
	available := []dashboardMiddleware{}
	if ing == nil {
		c.JSON(http.StatusOK, gin.H{"configured": false, "middlewares": []string{}, "pending": false, "available": available})
		return
	}
	controller, err := h.dashboardController(ctx, ing)
	if err != nil {
		fail(err)
		return
	}
	list, err := h.K8s.ListResources(ctx, k8s.VestaMiddlewareGVR, vestaSystemNS, "")
	if err != nil {
		fail(err)
		return
	}
	peer := ingressPeer(c.Request, readIngressSettings(ing).Host)
	for i := range list.Items {
		available = append(available, h.describeForDashboard(&list.Items[i], controller, peer))
	}
	sort.Slice(available, func(i, j int) bool { return available[i].Name < available[j].Name })
	c.JSON(http.StatusOK, gin.H{
		"configured":  true,
		"middlewares": dashboardMiddlewareNames(ing),
		"pending":     dashboardMiddlewaresPending(ing),
		"available":   available,
	})
}

// UpdateDashboardMiddlewares sets the ordered list for the dashboard's domain.
func (h *Handler) UpdateDashboardMiddlewares(c *gin.Context) {
	var req struct {
		Middlewares *[]string `json:"middlewares"`
		// AllowLockout confirms adding an allow list that may not include the caller.
		AllowLockout bool `json:"allowLockout"`
	}
	refuse := func(code int, message string) {
		c.JSON(code, models.ErrorResponse{Code: code, Message: message})
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Middlewares == nil {
		// Only an explicit empty list takes everything off.
		refuse(http.StatusBadRequest, "middlewares is required; send an empty list to use none")
		return
	}
	names := *req.Middlewares
	if dup := firstDuplicate(names); dup != "" {
		refuse(http.StatusBadRequest, "middleware listed twice: "+dup)
		return
	}

	ctx := c.Request.Context()
	ing, err := h.findUIIngress(ctx)
	if err != nil {
		refuse(http.StatusInternalServerError, err.Error())
		return
	}
	if ing == nil {
		refuse(http.StatusConflict, "the dashboard has no hostname yet; set one first")
		return
	}
	controller, err := h.dashboardController(ctx, ing)
	if err != nil {
		refuse(http.StatusInternalServerError, err.Error())
		return
	}

	current := dashboardMiddlewareNames(ing)
	peer := ingressPeer(c.Request, readIngressSettings(ing).Host)
	for _, name := range names {
		if !dnsName.MatchString(name) {
			refuse(http.StatusBadRequest, fmt.Sprintf("no such middleware: %q", name))
			return
		}
		mw, err := h.K8s.GetResource(ctx, k8s.VestaMiddlewareGVR, vestaSystemNS, name)
		if err != nil {
			refuse(http.StatusBadRequest, "no such middleware: "+name)
			return
		}
		about := h.describeForDashboard(mw, controller, peer)
		if about.Refusal != "" {
			refuse(http.StatusBadRequest, name+" cannot be used on the dashboard. "+about.Refusal)
			return
		}
		if about.Lockout != "" && !req.AllowLockout && !slices.Contains(current, name) {
			refuse(http.StatusConflict, name+": "+about.Lockout+" Send allowLockout to add it anyway.")
			return
		}
	}

	patch, err := json.Marshal(map[string]interface{}{"metadata": map[string]interface{}{
		"annotations": map[string]interface{}{dashboardMiddlewaresAnnotation: strings.Join(names, ",")},
	}})
	if err == nil {
		_, err = h.K8s.PatchResource(ctx, k8s.IngressGVR, ing.GetNamespace(), ing.GetName(), patch)
	}
	if err != nil {
		refuse(http.StatusInternalServerError, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"middlewares": names})

	h.auditLog(c, "ui_domain_middlewares_update", "ingress", ing.GetName(), ing.GetName(), "", "",
		map[string]interface{}{"from": current, "to": names})
}

// guardsDashboard answers the request, and returns true, when a middleware in front of the
// dashboard may not be changed to spec, or deleted when spec is nil. Developers can edit
// middlewares, but what guards Vesta itself is an admin's decision.
func (h *Handler) guardsDashboard(c *gin.Context, name string, spec map[string]interface{}) bool {
	ing, err := h.findUIIngress(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return true
	}
	if !slices.Contains(dashboardMiddlewareNames(ing), name) {
		return false
	}
	code, message := 0, ""
	switch {
	case c.GetString("role") != rbac.RoleAdmin:
		code, message = http.StatusForbidden, "this middleware is in front of the Vesta dashboard, so only an admin can change it"
	case spec == nil:
		code, message = http.StatusConflict, "this middleware is in front of the Vesta dashboard; remove it under Settings, SSL Certificates first"
	case dashboardRefusal(spec) != "":
		code, message = http.StatusConflict, "this middleware is in front of the Vesta dashboard. "+dashboardRefusal(spec)
	default:
		return false
	}
	c.JSON(code, models.ErrorResponse{Code: code, Message: message})
	return true
}
