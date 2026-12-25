package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
)

// hostPattern is a conservative DNS name check. Deliberately strict: this hostname ends
// up in an Ingress rule and an ACME order, and a malformed one fails somewhere far from
// where it was typed.
var hostPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)+$`)

// uiIngressComponent is the label the chart stamps on the dashboard's Ingress.
const uiIngressComponent = "ui"

// UIDomainSettings is what the dashboard shows and submits.
type UIDomainSettings struct {
	Host             string `json:"host"`
	TLS              bool   `json:"tls"`
	ClusterIssuer    string `json:"clusterIssuer"`
	IngressClassName string `json:"ingressClassName"`
}

// findUIIngress locates the dashboard's own Ingress by label.
//
// By label rather than name: the object is "<release>-ui", so an install created with
// `helm install myvesta` has a different name. Anything other than exactly one match is
// reported rather than guessed at, the same shape as observedComponents.
func (h *Handler) findUIIngress(ctx context.Context) (*unstructured.Unstructured, error) {
	ns := ReleaseNamespace()
	selector := "app.kubernetes.io/part-of=vesta,app.kubernetes.io/component=" + uiIngressComponent
	list, err := h.K8s.ListResources(ctx, k8s.IngressGVR, ns, selector)
	if err != nil {
		return nil, fmt.Errorf("listing the dashboard ingress: %w", err)
	}
	switch len(list.Items) {
	case 0:
		return nil, nil
	case 1:
		return &list.Items[0], nil
	default:
		return nil, fmt.Errorf("found %d ingresses labelled as the dashboard in %s; refusing to guess which to change", len(list.Items), ns)
	}
}

func (s UIDomainSettings) url() string {
	if s.TLS {
		return "https://" + s.Host
	}
	return "http://" + s.Host
}

// GetUIDomain reports how the dashboard is currently exposed.
func (h *Handler) GetUIDomain(c *gin.Context) {
	ctx := c.Request.Context()

	ing, err := h.findUIIngress(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	settings := UIDomainSettings{TLS: true, ClusterIssuer: h.instanceDefaultIssuer(ctx)}
	certReady, certMessage := false, ""

	if ing != nil {
		settings = readIngressSettings(ing)
		if settings.TLS {
			certReady, certMessage = h.certificateStatus(ctx, ing)
		}
	}
	classes, err := h.ingressClasses(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"configured":     ing != nil,
		"settings":       settings,
		"certReady":      certReady,
		"certMessage":    certMessage,
		"namespace":      ReleaseNamespace(),
		"ingressClasses": classes,
		// What the hostname has to point at.
		"addresses": h.ingressAddresses(ctx, ing),
	})
}

// ingressAddresses returns where the ingress controller can be reached from outside: what
// the dashboard's own Ingress reports, or before there is one, the load balancers serving
// web traffic. Empty when neither says, as on a cluster reached through its node addresses.
func (h *Handler) ingressAddresses(ctx context.Context, ing *unstructured.Unstructured) []string {
	out := []string{}
	add := func(v string) {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	if ing != nil {
		points, _, _ := unstructured.NestedSlice(ing.Object, "status", "loadBalancer", "ingress")
		for _, p := range points {
			if m, ok := p.(map[string]interface{}); ok {
				add(getNestedString(m, "ip"))
				add(getNestedString(m, "hostname"))
			}
		}
	}
	if len(out) > 0 {
		return out
	}
	services, err := h.K8s.Clientset.CoreV1().Services("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return out
	}
	for _, svc := range services.Items {
		if svc.Spec.Type != corev1.ServiceTypeLoadBalancer ||
			!slices.ContainsFunc(svc.Spec.Ports, func(p corev1.ServicePort) bool { return p.Port == 443 }) {
			continue
		}
		for _, p := range svc.Status.LoadBalancer.Ingress {
			add(p.IP)
			add(p.Hostname)
		}
	}
	return out
}

// certificateStatus reports whether cert-manager has issued for this Ingress yet.
func (h *Handler) certificateStatus(ctx context.Context, ing *unstructured.Unstructured) (bool, string) {
	tls, found, _ := unstructured.NestedSlice(ing.Object, "spec", "tls")
	if !found || len(tls) == 0 {
		return false, ""
	}
	entry, ok := tls[0].(map[string]interface{})
	if !ok {
		return false, ""
	}
	secretName := getNestedString(entry, "secretName")
	if secretName == "" {
		return false, ""
	}

	cert, err := h.K8s.GetResource(ctx, k8s.CertificateGVR, ing.GetNamespace(), secretName)
	if err != nil {
		// No Certificate object yet is the normal state moments after a change, not an
		// error worth surfacing as one.
		return false, "no certificate issued yet"
	}

	conditions, _, _ := unstructured.NestedSlice(cert.Object, "status", "conditions")
	for _, raw := range conditions {
		cond, ok := raw.(map[string]interface{})
		if !ok || getNestedString(cond, "type") != "Ready" {
			continue
		}
		if getNestedString(cond, "status") == "True" {
			return true, "certificate issued"
		}
		return false, getNestedString(cond, "message")
	}
	return false, "certificate pending"
}

func readIngressSettings(ing *unstructured.Unstructured) UIDomainSettings {
	s := UIDomainSettings{}

	rules, _, _ := unstructured.NestedSlice(ing.Object, "spec", "rules")
	if len(rules) > 0 {
		if rule, ok := rules[0].(map[string]interface{}); ok {
			s.Host = getNestedString(rule, "host")
		}
	}

	tls, _, _ := unstructured.NestedSlice(ing.Object, "spec", "tls")
	s.TLS = len(tls) > 0

	s.IngressClassName, _, _ = unstructured.NestedString(ing.Object, "spec", "ingressClassName")
	s.ClusterIssuer = ing.GetAnnotations()["cert-manager.io/cluster-issuer"]
	return s
}

// UpdateUIDomain changes the hostname and certificate issuer of the dashboard itself.
func (h *Handler) UpdateUIDomain(c *gin.Context) {
	var req UIDomainSettings
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	req.Host = strings.ToLower(strings.TrimSpace(req.Host))
	if !hostPattern.MatchString(req.Host) {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Code:    400,
			Message: fmt.Sprintf("%q is not a valid hostname", req.Host),
		})
		return
	}

	ctx := c.Request.Context()

	ing, err := h.findUIIngress(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	creating := ing == nil
	if creating {
		if ing, err = h.newUIIngress(ctx); err != nil {
			c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409, Message: err.Error()})
			return
		}
	}
	previous := readIngressSettings(ing)
	if req.IngressClassName, err = h.uiIngressClass(ctx, req.IngressClassName, previous.IngressClassName); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	// Read the backend and TLS secret off the live object rather than reconstructing
	// them. They match the ingress name in the stock chart, but that is a coincidence of
	// the templates, not a contract -- and a wrong service name produces an Ingress that
	// routes nowhere while looking entirely healthy.
	backend, secretName := existingBackend(ing)
	if req.ClusterIssuer, err = h.uiCertificateIssuer(ctx, req, secretName); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}

	patch := buildUIIngressPatch(backend, secretName, req)
	patch["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})[setInUIAnnotation] = "domain"
	if creating {
		applyToNew(ing, patch)
		_, err = h.K8s.CreateResource(ctx, k8s.IngressGVR, ing.GetNamespace(), ing.Object)
	} else {
		var body []byte
		if body, err = json.Marshal(patch); err == nil {
			_, err = h.K8s.PatchResource(ctx, k8s.IngressGVR, ing.GetNamespace(), ing.GetName(), body)
		}
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	h.followPublicURL(c, previous, req)

	c.JSON(http.StatusOK, gin.H{"settings": req, "previous": previous, "url": req.url()})

	h.auditLog(c, "ui_domain_update", "ingress", ing.GetName(), ing.GetName(), "", "",
		map[string]interface{}{"from": previous.Host, "to": req.Host, "clusterIssuer": req.ClusterIssuer})
}

// applyToNew fills an Ingress not created yet from the patch an existing one would get.
func applyToNew(ing *unstructured.Unstructured, patch map[string]interface{}) {
	spec := map[string]interface{}{}
	for key, value := range patch["spec"].(map[string]interface{}) {
		if value != nil {
			spec[key] = value
		}
	}
	ing.Object["spec"] = spec
	annotations := ing.GetAnnotations()
	for key, value := range patch["metadata"].(map[string]interface{})["annotations"].(map[string]interface{}) {
		if v, ok := value.(string); ok {
			annotations[key] = v
		}
	}
	ing.SetAnnotations(annotations)
}

// newUIIngress starts the Ingress the chart would have made with ui.ingress.enabled.
//
// It takes the dashboard Service's name, labels and Helm ownership, so that turning that
// value on later adopts this one instead of failing because it already exists.
func (h *Handler) newUIIngress(ctx context.Context) (*unstructured.Unstructured, error) {
	list, err := h.K8s.Clientset.CoreV1().Services(ReleaseNamespace()).List(ctx,
		metav1.ListOptions{LabelSelector: "app.kubernetes.io/part-of=vesta,app.kubernetes.io/component=" + uiIngressComponent})
	if err != nil {
		return nil, err
	}
	if len(list.Items) != 1 {
		return nil, fmt.Errorf("expected one service for the dashboard in %s, found %d", ReleaseNamespace(), len(list.Items))
	}
	svc := list.Items[0]
	ing := &unstructured.Unstructured{Object: map[string]interface{}{"spec": map[string]interface{}{}}}
	ing.SetAPIVersion("networking.k8s.io/v1")
	ing.SetKind("Ingress")
	ing.SetName(svc.Name)
	ing.SetNamespace(svc.Namespace)
	ing.SetLabels(svc.Labels)
	// NGINX refuses uploads over 1 MB by default, and a backup can be larger.
	annotations := map[string]string{"nginx.ingress.kubernetes.io/proxy-body-size": "64m"}
	for key, value := range svc.Annotations {
		if strings.HasPrefix(key, "meta.helm.sh/") {
			annotations[key] = value
		}
	}
	ing.SetAnnotations(annotations)
	return ing, nil
}

// uiIngressClass picks the class for the dashboard: the one asked for, the one it has, the
// default for apps, or the cluster's. With none of those nothing would serve the hostname.
func (h *Handler) uiIngressClass(ctx context.Context, asked, current string) (string, error) {
	if asked != "" && asked != current {
		return asked, h.checkIngressClass(ctx, asked)
	}
	if current != "" {
		return current, nil
	}
	if cfg, err := h.vestaConfig(ctx); err == nil {
		if name, _, _ := unstructured.NestedString(cfg.Object, "spec", "ingressClassName"); name != "" {
			return name, nil
		}
	}
	classes, err := h.ingressClasses(ctx)
	if err != nil {
		return "", err
	}
	for _, k := range classes {
		if k.Default || len(classes) == 1 {
			return k.Name, nil
		}
	}
	if len(classes) > 1 {
		return "", fmt.Errorf("choose which ingress class serves the dashboard")
	}
	return "", fmt.Errorf("the cluster has no ingress controller to serve a hostname; install one such as Traefik or ingress-nginx first")
}

// uiCertificateIssuer settles who issues the certificate. HTTPS with nobody to issue one is
// refused, since the browser would be shown the ingress controller's own certificate.
func (h *Handler) uiCertificateIssuer(ctx context.Context, req UIDomainSettings, secretName string) (string, error) {
	if !req.TLS {
		return "", nil
	}
	issuer := req.ClusterIssuer
	if issuer == "" {
		if _, err := h.K8s.Clientset.CoreV1().Secrets(ReleaseNamespace()).Get(ctx, secretName, metav1.GetOptions{}); err == nil {
			// Supplied by hand, or issued earlier and still named here: leave it be.
			if ing, err := h.findUIIngress(ctx); err == nil && ing != nil && readIngressSettings(ing).ClusterIssuer == "" {
				return "", nil
			}
		}
		if issuer = h.instanceDefaultIssuer(ctx); issuer == "" {
			return "", fmt.Errorf("there is no certificate issuer yet: add one under SSL Certificates, or turn HTTPS off for now")
		}
	}
	// An issuer that does not exist produces an Ingress that never gets a certificate,
	// and cert-manager reports that far from here. Check it while we can still say so.
	if _, err := h.K8s.GetClusterResource(ctx, k8s.ClusterIssuerGVR, issuer); err != nil {
		return "", fmt.Errorf("no certificate issuer named %q; create it under SSL Certificates first", issuer)
	}
	return issuer, nil
}

// existingBackend returns the service the dashboard ingress currently points at, and the
// TLS secret it currently uses, falling back to the chart's naming when absent.
func existingBackend(ing *unstructured.Unstructured) (service string, secret string) {
	service = ing.GetName()
	secret = ing.GetName() + "-tls"

	rules, _, _ := unstructured.NestedSlice(ing.Object, "spec", "rules")
	if len(rules) > 0 {
		if rule, ok := rules[0].(map[string]interface{}); ok {
			paths, _, _ := unstructured.NestedSlice(rule, "http", "paths")
			if len(paths) > 0 {
				if path, ok := paths[0].(map[string]interface{}); ok {
					if n, found, _ := unstructured.NestedString(path, "backend", "service", "name"); found && n != "" {
						service = n
					}
				}
			}
		}
	}

	tls, _, _ := unstructured.NestedSlice(ing.Object, "spec", "tls")
	if len(tls) > 0 {
		if entry, ok := tls[0].(map[string]interface{}); ok {
			if n := getNestedString(entry, "secretName"); n != "" {
				secret = n
			}
		}
	}
	return service, secret
}

// buildUIIngressPatch produces the merge patch for a hostname and issuer change.
//
// The rules and tls lists are sent whole. PatchResource uses a JSON merge patch, which
// replaces arrays outright rather than merging them, so a partial list would silently
// drop the backend and leave an Ingress that routes nowhere.
func buildUIIngressPatch(service, secretName string, s UIDomainSettings) map[string]interface{} {
	spec := map[string]interface{}{
		"rules": []interface{}{
			map[string]interface{}{
				"host": s.Host,
				"http": map[string]interface{}{
					"paths": []interface{}{
						map[string]interface{}{
							"path":     "/",
							"pathType": "Prefix",
							"backend": map[string]interface{}{
								"service": map[string]interface{}{
									"name": service,
									"port": map[string]interface{}{"number": int64(80)},
								},
							},
						},
					},
				},
			},
		},
	}

	if s.TLS {
		spec["tls"] = []interface{}{
			map[string]interface{}{
				"hosts":      []interface{}{s.Host},
				"secretName": secretName,
			},
		}
	} else {
		// Explicit null: merge-patch semantics require it to remove a key, and leaving a
		// stale tls block would keep cert-manager ordering for a host we no longer serve.
		spec["tls"] = nil
	}

	annotations := map[string]interface{}{}
	if s.TLS && s.ClusterIssuer != "" {
		annotations["cert-manager.io/cluster-issuer"] = s.ClusterIssuer
	} else {
		annotations["cert-manager.io/cluster-issuer"] = nil
	}

	if s.IngressClassName != "" {
		spec["ingressClassName"] = s.IngressClassName
	}

	return map[string]interface{}{
		"metadata": map[string]interface{}{"annotations": annotations},
		"spec":     spec,
	}
}
