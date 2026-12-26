package handlers

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/services"
)

const (
	certIssued    = services.CertIssued
	certExpiring  = services.CertExpiring
	certPending   = services.CertPending
	certFailed    = services.CertFailed
	certExpired   = services.CertExpired
	certUnmanaged = services.CertUnmanaged
)

// expiringWithin is shorter than the third of its life at which cert-manager renews a
// 90-day certificate, so reaching it means renewal is not happening.
const expiringWithin = 14 * 24 * time.Hour

type appCertificate struct {
	Environment string   `json:"environment"`
	Hosts       []string `json:"hosts"`
	State       string   `json:"state"`
	Message     string   `json:"message,omitempty"`
	Issuer      string   `json:"issuer,omitempty"`
	IssuedAt    string   `json:"issuedAt,omitempty"`
	ExpiresAt   string   `json:"expiresAt,omitempty"`
	RenewsAt    string   `json:"renewsAt,omitempty"`

	secret string
}

// GetAppCertificates reports, per environment, whether each TLS certificate exists and,
// when it does not, why. It reads the certificate actually being served from its Secret,
// so one the user supplied is covered as well as one cert-manager issues.
func (h *Handler) GetAppCertificates(c *gin.Context) {
	ctx := c.Request.Context()
	appID := c.Param("appId")
	app, err := h.K8s.GetResource(ctx, k8s.VestaAppGVR, vestaSystemNS, appID)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "app not found"})
		return
	}
	project, _, _ := unstructured.NestedString(app.Object, "spec", "project")

	items := []appCertificate{}
	for _, env := range environmentsWithTLS(app.Object) {
		items = append(items, h.environmentCertificates(ctx, appID, env, project+"-"+env)...)
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func environmentsWithTLS(app map[string]interface{}) []string {
	var out []string
	envs, _, _ := unstructuredNestedSlice(app, "spec", "environments")
	for _, raw := range envs {
		env, _ := raw.(map[string]interface{})
		if name := getNestedString(env, "name"); name != "" && ingressWantsTLS(app, env) {
			out = append(out, name)
		}
	}
	return out
}

// certificatePause spaces out ListCertificates' requests. They share a rate limit with
// everything the UI asks for, and nobody is waiting for them.
var certificatePause = 500 * time.Millisecond

// ListCertificates reports every app's certificates, for the monitor.
func (h *Handler) ListCertificates(ctx context.Context) ([]services.CertificateStatus, error) {
	apps, err := h.K8s.ListResources(ctx, k8s.VestaAppGVR, vestaSystemNS, "")
	if err != nil {
		return nil, fmt.Errorf("listing apps: %w", err)
	}
	var out []services.CertificateStatus
	for _, app := range apps.Items {
		project, _, _ := unstructured.NestedString(app.Object, "spec", "project")
		for _, env := range environmentsWithTLS(app.Object) {
			for _, cert := range h.environmentCertificates(ctx, app.GetName(), env, project+"-"+env) {
				if cert.State == certUnmanaged {
					continue
				}
				expires, _ := time.Parse(time.RFC3339, cert.ExpiresAt)
				out = append(out, services.CertificateStatus{Project: project, App: app.GetName(), Environment: env,
					Secret: cert.secret, Hosts: cert.Hosts, State: cert.State, Message: cert.Message, ExpiresAt: expires})
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(certificatePause):
			}
		}
	}
	return out, nil
}

// ingressWantsTLS mirrors the operator: an environment's own setting wins over the app's.
func ingressWantsTLS(app, env map[string]interface{}) bool {
	if tls, ok, _ := unstructured.NestedBool(env, "ingress", "tls"); ok {
		return tls
	}
	tls, _, _ := unstructured.NestedBool(app, "spec", "ingress", "tls")
	return tls
}

func (h *Handler) environmentCertificates(ctx context.Context, appID, env, namespace string) []appCertificate {
	var out []appCertificate
	// The second ingress serves the domains that redirect to the main one.
	for _, name := range []string{appID, appID + "-redirect"} {
		ing, err := h.K8s.GetResource(ctx, k8s.IngressGVR, namespace, name)
		if k8serrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			out = append(out, appCertificate{Environment: env, Hosts: []string{}, State: certPending,
				Message: "Could not read the ingress: " + firstLineOf(err.Error())})
			continue
		}
		tls, _, _ := unstructured.NestedSlice(ing.Object, "spec", "tls")
		if len(tls) == 0 {
			out = append(out, appCertificate{Environment: env, Hosts: ingressHosts(ing), State: certUnmanaged,
				Message: "Certificates are left to your ingress controller or annotations, so Vesta cannot check them."})
		}
		for _, raw := range tls {
			entry, _ := raw.(map[string]interface{})
			hosts, _, _ := unstructured.NestedStringSlice(entry, "hosts")
			secret := getNestedString(entry, "secretName")
			cert := h.inspectCertificate(ctx, namespace, secret, hosts,
				ing.GetAnnotations()[ClusterIssuerAnnotation])
			cert.Environment, cert.secret = env, secret
			out = append(out, cert)
		}
	}
	return out
}

func ingressHosts(ing *unstructured.Unstructured) []string {
	hosts := []string{}
	rules, _, _ := unstructured.NestedSlice(ing.Object, "spec", "rules")
	for _, raw := range rules {
		rule, _ := raw.(map[string]interface{})
		if host := getNestedString(rule, "host"); host != "" {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

func (h *Handler) inspectCertificate(ctx context.Context, namespace, secretName string, hosts []string, clusterIssuer string) appCertificate {
	if hosts == nil {
		hosts = []string{}
	}
	out := appCertificate{Hosts: hosts, Issuer: clusterIssuer}
	request := h.certificateRequest(ctx, namespace, secretName)
	out.RenewsAt, _, _ = unstructured.NestedString(request, "status", "renewalTime")

	leaf, secretProblem := h.servedCertificate(ctx, namespace, secretName)
	if leaf != nil {
		out.IssuedAt = leaf.NotBefore.UTC().Format(time.RFC3339)
		out.ExpiresAt = leaf.NotAfter.UTC().Format(time.RFC3339)
		if name := issuerName(leaf); name != "" {
			out.Issuer = name
		}
		left := time.Until(leaf.NotAfter)
		var uncovered []string
		for _, host := range hosts {
			if leaf.VerifyHostname(host) != nil {
				uncovered = append(uncovered, host)
			}
		}
		switch {
		case len(uncovered) > 0:
			// Usual just after a domain is added: the old certificate is served until
			// the replacement arrives.
			out.State, out.Message = certFailed, "The certificate does not cover "+strings.Join(uncovered, ", ")+"."
			if request != nil && !certificateReady(request) {
				state, why := h.whyNotIssued(ctx, namespace, request, hosts)
				out.State, out.Message = state, out.Message+" "+why
			}
		case left <= 0:
			out.State, out.Message = certExpired, "The certificate has expired."
			if request != nil && !certificateReady(request) {
				_, why := h.whyNotIssued(ctx, namespace, request, hosts)
				out.Message += " " + why
			}
		case left < expiringWithin && (out.RenewsAt == "" || pastTime(out.RenewsAt)):
			out.State = certExpiring
			if request == nil {
				out.Message = "Vesta does not renew this certificate. Replace it before it expires."
			} else {
				_, why := h.whyNotIssued(ctx, namespace, request, hosts)
				out.Message = "It should have renewed by now. " + why
			}
		default:
			out.State = certIssued
		}
		return out
	}

	switch {
	case secretProblem != "":
		out.State, out.Message = certFailed, secretProblem
	case request != nil:
		out.State, out.Message = h.whyNotIssued(ctx, namespace, request, hosts)
	case clusterIssuer == "":
		out.State = certFailed
		out.Message = fmt.Sprintf("No SSL provider is selected and the secret %q does not exist, so nothing will create this certificate.", secretName)
	default:
		out.State, out.Message = h.whyNotRequested(ctx, clusterIssuer)
	}
	return out
}

// servedCertificate returns the certificate in a TLS secret, or what is wrong with the
// secret. Both are empty when there is no secret, or cert-manager has yet to fill it.
func (h *Handler) servedCertificate(ctx context.Context, namespace, name string) (*x509.Certificate, string) {
	secret, err := h.K8s.Clientset.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return nil, ""
	}
	if err != nil {
		return nil, fmt.Sprintf("Could not read the secret %q: %s", name, firstLineOf(err.Error()))
	}
	data := secret.Data["tls.crt"]
	if len(data) == 0 {
		return nil, ""
	}
	if block, _ := pem.Decode(data); block != nil {
		if leaf, err := x509.ParseCertificate(block.Bytes); err == nil {
			return leaf, ""
		}
	}
	return nil, fmt.Sprintf("The secret %q does not hold a valid certificate.", name)
}

func issuerName(cert *x509.Certificate) string {
	if cert.Issuer.String() == cert.Subject.String() {
		return "self-signed"
	}
	if len(cert.Issuer.Organization) > 0 {
		return cert.Issuer.Organization[0]
	}
	return cert.Issuer.CommonName
}

// certificateRequest finds cert-manager's Certificate for a secret, or nil.
func (h *Handler) certificateRequest(ctx context.Context, namespace, secretName string) map[string]interface{} {
	list, err := h.K8s.ListResources(ctx, k8s.CertificateGVR, namespace, "")
	if err != nil {
		return nil // cert-manager is not installed, or not readable
	}
	for i := range list.Items {
		if name, _, _ := unstructured.NestedString(list.Items[i].Object, "spec", "secretName"); name == secretName {
			return list.Items[i].Object
		}
	}
	return nil
}

func certificateCondition(cert map[string]interface{}, kind string) (status, message string) {
	conditions, _, _ := unstructured.NestedSlice(cert, "status", "conditions")
	for _, raw := range conditions {
		if cond, _ := raw.(map[string]interface{}); getNestedString(cond, "type") == kind {
			return getNestedString(cond, "status"), getNestedString(cond, "message")
		}
	}
	return "", ""
}

func certificateReady(cert map[string]interface{}) bool {
	status, _ := certificateCondition(cert, "Ready")
	return status == "True"
}

// whyNotIssued explains a certificate cert-manager is working on. After a failure it
// waits an hour or more before trying again, which is worth saying: until then nothing
// appears to happen.
func (h *Handler) whyNotIssued(ctx context.Context, namespace string, cert map[string]interface{}, hosts []string) (state, message string) {
	issuing, issuingMessage := certificateCondition(cert, "Issuing")
	_, readyMessage := certificateCondition(cert, "Ready")
	failedAt, _, _ := unstructured.NestedString(cert, "status", "lastFailureTime")

	if failedAt != "" && issuing != "True" {
		if issuingMessage == "" {
			issuingMessage = readyMessage
		}
		return certFailed, strings.TrimSpace("The last attempt failed and will be retried automatically. " + firstLineOf(issuingMessage))
	}
	if reason := h.challengeProblem(ctx, namespace, hosts); reason != "" {
		return certPending, "Waiting for the domain check: " + reason
	}
	if issuing == "True" && issuingMessage != "" {
		readyMessage = issuingMessage
	}
	if readyMessage == "" {
		readyMessage = "The certificate has been requested. This usually takes a minute or two."
	}
	return certPending, firstLineOf(readyMessage)
}

// challengeProblem is what the certificate authority's check of a domain is waiting on.
// Reading challenges is a permission older installs lack; without it this says nothing.
func (h *Handler) challengeProblem(ctx context.Context, namespace string, hosts []string) string {
	list, err := h.K8s.ListResources(ctx, k8s.ChallengeGVR, namespace, "")
	if err != nil {
		return ""
	}
	for _, item := range list.Items {
		domain, _, _ := unstructured.NestedString(item.Object, "spec", "dnsName")
		reason, _, _ := unstructured.NestedString(item.Object, "status", "reason")
		for _, host := range hosts {
			if reason != "" && strings.EqualFold(strings.TrimPrefix(host, "*."), domain) {
				return domain + ": " + firstLineOf(reason)
			}
		}
	}
	return ""
}

// whyNotRequested explains an ingress that names a provider but has no Certificate.
func (h *Handler) whyNotRequested(ctx context.Context, clusterIssuer string) (state, message string) {
	if _, err := h.K8s.GetClusterResource(ctx, k8s.CRDGVR, services.ClusterIssuerCRD); k8serrors.IsNotFound(err) {
		return certFailed, "cert-manager is not installed in this cluster, so no certificate can be issued."
	}
	if _, err := h.K8s.GetClusterResource(ctx, k8s.ClusterIssuerGVR, clusterIssuer); k8serrors.IsNotFound(err) {
		return certFailed, fmt.Sprintf("The SSL provider %q does not exist.", clusterIssuer)
	}
	return certPending, "Waiting for cert-manager to pick up the request."
}

func pastTime(value string) bool {
	t, err := time.Parse(time.RFC3339, value)
	return err == nil && time.Now().After(t)
}
