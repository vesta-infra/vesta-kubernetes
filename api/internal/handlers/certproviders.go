package handlers

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
	"kubernetes.getvesta.sh/api/internal/services"
	"kubernetes.getvesta.sh/api/internal/version"
)

// cpanelWebhookPurpose prefixes the helm Job that installs the cPanel webhook, which is
// also how a running one is recognised in the update history.
const cpanelWebhookPurpose = "cpanel-webhook"

const selfUpdateOff = "self-update is turned off for this installation, so Vesta cannot run helm itself"

// vestaConfigName is the singleton cluster-scoped VestaConfig the Helm chart creates.
const vestaConfigName = "vesta"

// GetCertManagerStatus reports whether cert-manager is installed, so the settings page can
// show install instructions instead of a form whose submissions would go nowhere.
func (h *Handler) GetCertManagerStatus(c *gin.Context) {
	ctx := c.Request.Context()

	ready, err := h.certManagerReady(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "cannot check for cert-manager: " + err.Error()})
		return
	}
	if !ready {
		installing := h.installing(ctx, services.CertManagerPurpose)
		out := gin.H{
			"installed":  false,
			"namespace":  h.CertProvider.Namespace(),
			"version":    services.CertManagerVersion,
			"installing": installing,
			"canInstall": h.Updater != nil && h.Updater.SelfUpdateAvailable(ctx, ReleaseNamespace()),
		}
		if !installing {
			out["lastError"] = h.installError(ctx, services.CertManagerPurpose)
		}
		c.JSON(http.StatusOK, out)
		return
	}

	// The cPanel webhook is optional and installed separately from cert-manager, so the
	// form needs to know whether picking cPanel can work before the user fills it in.
	cpanelGroup, _ := h.CertProvider.CPanelWebhookGroup()
	canInstall, reason := h.canInstallCPanelWebhook(ctx)
	lastError := ""
	if cpanelGroup == "" {
		lastError = h.installError(ctx, cpanelWebhookPurpose)
	}

	c.JSON(http.StatusOK, gin.H{
		"installed": true,
		"namespace": h.CertProvider.Namespace(),
		"cpanelWebhook": gin.H{
			"installed":  cpanelGroup != "",
			"groupName":  cpanelGroup,
			"installing": cpanelGroup == "" && h.installing(ctx, cpanelWebhookPurpose),
			// The last install attempt's failure, so the form can stop waiting and say why.
			"lastError":  lastError,
			"canInstall": canInstall,
			// Why the button is not offered, so the form can show the helm command instead.
			"cannotInstallReason": reason,
		},
	})
}

// canInstallCPanelWebhook reports whether the in-cluster helm Job can turn the webhook
// on. It re-applies the chart at the running version, so it needs the upgrader that
// selfUpdate provides and a version that names a published chart.
func (h *Handler) canInstallCPanelWebhook(ctx context.Context) (bool, string) {
	if h.Updater == nil || !h.Updater.SelfUpdateAvailable(ctx, ReleaseNamespace()) {
		return false, selfUpdateOff
	}
	if !semverPattern.MatchString(version.Version) {
		return false, "this is a development build (" + version.Version + "), which has no published chart to re-apply"
	}
	return true, ""
}

// installing reports whether the Job installing something is still running.
func (h *Handler) installing(ctx context.Context, purpose string) bool {
	if h.DB == nil {
		return false
	}
	running, err := h.DB.RunningUpdate(ctx)
	return err == nil && running != nil && strings.HasPrefix(running.JobName, "vesta-"+purpose+"-")
}

// installError returns why the most recent attempt to install something failed, or "" if it
// did not or was never tried.
func (h *Handler) installError(ctx context.Context, purpose string) string {
	if h.DB == nil {
		return ""
	}
	history, err := h.DB.ListUpdateHistory(ctx, 10)
	if err != nil {
		return ""
	}
	for _, r := range history {
		if !strings.HasPrefix(r.JobName, "vesta-"+purpose+"-") {
			continue
		}
		if r.Status == "failed" {
			if r.Message == "" {
				return "the install job failed; its log is under Settings → System"
			}
			return r.Message
		}
		return ""
	}
	return ""
}

// certManagerReady reports whether cert-manager is usable. Its CRDs are the sign that it is
// there, except after an install from here that failed or is not finished: those leave the
// CRDs behind with nothing running.
func (h *Handler) certManagerReady(ctx context.Context) (bool, error) {
	_, err := h.K8s.GetClusterResource(ctx, k8s.CRDGVR, services.ClusterIssuerCRD)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if h.installing(ctx, services.CertManagerPurpose) {
		return false, nil
	}
	if h.installError(ctx, services.CertManagerPurpose) == "" {
		return true, nil
	}
	deployments, err := h.K8s.Clientset.AppsV1().Deployments(h.CertProvider.Namespace()).List(ctx,
		metav1.ListOptions{LabelSelector: "app.kubernetes.io/instance=cert-manager"})
	if err != nil {
		return false, err
	}
	for _, d := range deployments.Items {
		if d.Status.AvailableReplicas == 0 {
			return false, nil
		}
	}
	return len(deployments.Items) > 0, nil
}

// InstallCertManager installs cert-manager, for a cluster that does not have it.
func (h *Handler) InstallCertManager(c *gin.Context) {
	ctx := c.Request.Context()
	ready, err := h.certManagerReady(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "cannot check for cert-manager: " + err.Error()})
		return
	}
	if ready {
		c.JSON(http.StatusOK, gin.H{"status": "installed"})
		return
	}
	if h.Updater == nil || !h.Updater.SelfUpdateAvailable(ctx, ReleaseNamespace()) {
		c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409, Message: selfUpdateOff})
		return
	}

	// Runs helm with the upgrader's cluster-wide rights, the same as an upgrade, so it
	// costs the same fresh proof of identity.
	userID := c.GetString("userId")
	if !h.requireReauth(c, userID) {
		return
	}
	jobName, err := h.Updater.InstallCertManager(ctx, ReleaseNamespace(), h.CertProvider.Namespace(), userID)
	if err != nil {
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "already running") {
			status = http.StatusConflict
		}
		c.JSON(status, models.ErrorResponse{Code: status, Message: err.Error()})
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"status": "started", "job": jobName})
	h.auditLog(c, "ssl_cert_manager_install", "system", jobName, "cert-manager", "", "",
		map[string]interface{}{"version": services.CertManagerVersion, "job": jobName})
}

// InstallCPanelWebhook turns on certManager.cpanelWebhook by re-running helm at the
// version already installed, with that one value added. It goes through helm rather
// than creating the objects directly so the release stays the source of truth: the next
// upgrade keeps the webhook instead of deleting objects helm never knew about.
func (h *Handler) InstallCPanelWebhook(c *gin.Context) {
	ctx := c.Request.Context()

	if _, err := h.K8s.GetClusterResource(ctx, k8s.CRDGVR, services.ClusterIssuerCRD); err != nil {
		c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409, Message: "cert-manager is not installed; the webhook's certificate is issued by it, so install cert-manager first"})
		return
	}
	if group, _ := h.CertProvider.CPanelWebhookGroup(); group != "" {
		c.JSON(http.StatusOK, gin.H{"status": "installed", "groupName": group})
		return
	}
	if ok, reason := h.canInstallCPanelWebhook(ctx); !ok {
		c.JSON(http.StatusConflict, models.ErrorResponse{
			Code:    409,
			Message: reason,
			Details: "helm upgrade <release> <chart> --reuse-values --set certManager.cpanelWebhook.enabled=true",
		})
		return
	}

	// Runs helm with the upgrader's cluster-wide rights, the same as an upgrade, so it
	// costs the same fresh proof of identity.
	userID := c.GetString("userId")
	if !h.requireReauth(c, userID) {
		return
	}

	jobName, err := h.Updater.Start(ctx, services.UpdateRequest{
		Version:     version.Version,
		Namespace:   ReleaseNamespace(),
		TriggeredBy: userID,
		Purpose:     cpanelWebhookPurpose,
		Set:         []string{"certManager.cpanelWebhook.enabled=true"},
	})
	if err != nil {
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "already running") {
			status = http.StatusConflict
		}
		c.JSON(status, models.ErrorResponse{Code: status, Message: err.Error()})
		return
	}

	c.JSON(http.StatusAccepted, gin.H{"status": "started", "job": jobName})
	h.auditLog(c, "ssl_cpanel_webhook_install", "system", jobName, "cpanel webhook", "", "",
		map[string]interface{}{"version": version.Version, "job": jobName})
}

// resolveCPanelGroup fills dnsConfig.groupName for a cPanel provider with the group the
// installed webhook serves. An issuer naming a group nobody serves never solves a
// challenge, and cert-manager reports that in terms that say nothing about cPanel, so
// creating one is refused here with the fix instead. Reports false after writing the
// error response.
func (h *Handler) resolveCPanelGroup(c *gin.Context, spec *services.ProviderSpec) bool {
	if spec.DNSProvider != services.DNSCPanel {
		return true
	}
	if spec.DNSConfig == nil {
		spec.DNSConfig = map[string]string{}
	}
	// An explicit group is for a webhook that discovery cannot see from here; trust it.
	if g := strings.TrimSpace(spec.DNSConfig["groupName"]); g != "" {
		spec.DNSConfig["groupName"] = g
		return true
	}
	group, err := h.CertProvider.CPanelWebhookGroup()
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, models.ErrorResponse{Code: 503, Message: "cannot check for the cPanel webhook: " + err.Error()})
		return false
	}
	if group == "" {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Code: 400,
			Message: "the cPanel DNS webhook is not running in this cluster. cert-manager needs it to " +
				"create DNS records in cPanel: enable certManager.cpanelWebhook in the Vesta Helm chart, " +
				"or install github.com/jamesorlakin/cert-manager-cpanel-dns-webhook",
		})
		return false
	}
	spec.DNSConfig["groupName"] = group
	return true
}

// ListSSLProviders returns every ClusterIssuer in the cluster, flagging the ones Vesta
// created. Issuers made out-of-band stay selectable — hiding them would make an existing
// working setup look broken — but the UI does not offer to edit them.
func (h *Handler) ListSSLProviders(c *gin.Context) {
	ctx := c.Request.Context()

	defaultIssuer := h.instanceDefaultIssuer(ctx)

	list, err := h.K8s.ListResources(ctx, k8s.ClusterIssuerGVR, "", "")
	if err != nil {
		if apierrors.IsNotFound(err) {
			c.JSON(http.StatusOK, gin.H{"providers": []services.Provider{}, "certManagerInstalled": false})
			return
		}
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	providers := make([]services.Provider, 0, len(list.Items))
	for i := range list.Items {
		providers = append(providers, services.ProviderFromIssuer(&list.Items[i], defaultIssuer))
	}
	sort.Slice(providers, func(i, j int) bool { return providers[i].Name < providers[j].Name })
	ready, err := h.certManagerReady(ctx)

	c.JSON(http.StatusOK, gin.H{
		"providers":            providers,
		"certManagerInstalled": err != nil || ready,
		"default":              defaultIssuer,
	})
}

// CreateSSLProvider creates a ClusterIssuer and the Secret holding its credentials.
func (h *Handler) CreateSSLProvider(c *gin.Context) {
	var spec services.ProviderSpec
	if err := c.ShouldBindJSON(&spec); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "invalid request body"})
		return
	}
	if err := services.ValidateSpec(spec); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	if !h.resolveCPanelGroup(c, &spec) {
		return
	}

	ctx := c.Request.Context()

	// IsNotFound covers both "no such issuer" (fine, we are creating it) and "no such
	// resource type" (cert-manager absent). The create below distinguishes them: it
	// succeeds in the first case and fails in the second.
	if _, err := h.K8s.GetClusterResource(ctx, k8s.ClusterIssuerGVR, spec.Name); err == nil {
		c.JSON(http.StatusConflict, models.ErrorResponse{Code: 409, Message: fmt.Sprintf("a certificate issuer named %q already exists", spec.Name)})
		return
	} else if !apierrors.IsNotFound(err) {
		c.JSON(http.StatusServiceUnavailable, models.ErrorResponse{Code: 503, Message: "cert-manager is not available: " + err.Error()})
		return
	}

	// Credentials first: an issuer that references a Secret which does not exist yet sits
	// Pending with a message about the missing Secret, which reads like a Vesta bug.
	if err := h.CertProvider.SaveCredentials(ctx, spec); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "cannot store provider credentials: " + err.Error()})
		return
	}

	obj := h.CertProvider.BuildClusterIssuer(spec)
	if _, err := h.K8s.CreateClusterResource(ctx, k8s.ClusterIssuerGVR, obj); err != nil {
		// Roll the credentials back so a failed create does not leave an orphan Secret
		// that a later provider of the same name would silently inherit.
		_ = h.CertProvider.DeleteCredentials(ctx, spec.Name)
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	c.JSON(http.StatusCreated, gin.H{"name": spec.Name, "kind": spec.Kind})
	h.auditLog(c, "ssl_provider_create", "ssl_provider", spec.Name, spec.Name, "", "", auditMeta(spec))
}

// UpdateSSLProvider replaces a Vesta-managed issuer's spec.
func (h *Handler) UpdateSSLProvider(c *gin.Context) {
	name := c.Param("name")

	var spec services.ProviderSpec
	if err := c.ShouldBindJSON(&spec); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "invalid request body"})
		return
	}
	spec.Name = name
	if err := services.ValidateSpec(spec); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: err.Error()})
		return
	}
	if !h.resolveCPanelGroup(c, &spec) {
		return
	}

	ctx := c.Request.Context()

	existing, err := h.K8s.GetClusterResource(ctx, k8s.ClusterIssuerGVR, name)
	if err != nil {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "certificate issuer not found"})
		return
	}
	// Refuse to rewrite an issuer Vesta did not create. Its shape is the admin's, and
	// replacing it wholesale from a form that models only what Vesta supports would drop
	// solvers and selectors we never read.
	if !services.ProviderFromIssuer(existing, "").Managed {
		c.JSON(http.StatusConflict, models.ErrorResponse{
			Code:    409,
			Message: "this issuer was created outside Vesta; edit it with kubectl, or delete it and recreate it here",
		})
		return
	}

	if err := h.CertProvider.SaveCredentials(ctx, spec); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: "cannot store provider credentials: " + err.Error()})
		return
	}

	// Replace the spec and refresh the labels, but keep the rest of the object — notably
	// resourceVersion, which the update needs to detect a concurrent write.
	obj := h.CertProvider.BuildClusterIssuer(spec)
	existing.Object["spec"] = obj["spec"]
	if newMeta, ok := obj["metadata"].(map[string]interface{}); ok {
		if labels, ok := newMeta["labels"].(map[string]interface{}); ok {
			stringLabels := make(map[string]string, len(labels))
			for k, v := range labels {
				if sv, ok := v.(string); ok {
					stringLabels[k] = sv
				}
			}
			existing.SetLabels(stringLabels)
		}
	}

	if _, err := h.K8s.UpdateClusterResource(ctx, k8s.ClusterIssuerGVR, existing); err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"name": name, "kind": spec.Kind})
	h.auditLog(c, "ssl_provider_update", "ssl_provider", name, name, "", "", auditMeta(spec))
}

// DeleteSSLProvider removes an issuer and its credentials. It refuses while apps still
// reference it, because deleting the issuer does not revoke the certificates already
// issued — the breakage surfaces weeks later as a silent renewal failure.
func (h *Handler) DeleteSSLProvider(c *gin.Context) {
	name := c.Param("name")
	ctx := c.Request.Context()

	if c.Query("force") != "true" {
		refs, err := h.appsReferencingIssuer(ctx, name)
		if err != nil {
			c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
			return
		}
		if len(refs) > 0 {
			c.JSON(http.StatusConflict, gin.H{
				"code": 409,
				"message": fmt.Sprintf("%d app(s) still use this provider: %s. Their certificates will stop renewing.",
					len(refs), strings.Join(refs, ", ")),
				"apps": refs,
			})
			return
		}
	}

	if h.instanceDefaultIssuer(ctx) == name {
		c.JSON(http.StatusConflict, models.ErrorResponse{
			Code:    409,
			Message: "this provider is the instance default; set a different default before deleting it",
		})
		return
	}

	if err := h.K8s.DeleteClusterResource(ctx, k8s.ClusterIssuerGVR, name); err != nil && !apierrors.IsNotFound(err) {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{Code: 500, Message: err.Error()})
		return
	}
	if err := h.CertProvider.DeleteCredentials(ctx, name); err != nil {
		// The issuer is already gone; report success but say the cleanup was partial.
		c.JSON(http.StatusOK, gin.H{"status": "removed", "warning": "credentials could not be fully removed: " + err.Error()})
		h.auditLog(c, "ssl_provider_delete", "ssl_provider", name, name, "", "", nil)
		return
	}

	c.JSON(http.StatusOK, gin.H{"status": "removed"})
	h.auditLog(c, "ssl_provider_delete", "ssl_provider", name, name, "", "", nil)
}

// SetDefaultSSLProvider writes VestaConfig.spec.clusterIssuer, the operator's only source
// for the instance-wide fallback.
func (h *Handler) SetDefaultSSLProvider(c *gin.Context) {
	var req struct {
		Name string `json:"name"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "invalid request body"})
		return
	}

	ctx := c.Request.Context()

	// An empty name clears the default, leaving apps with no issuer of their own without
	// TLS rather than silently pointing them at an arbitrary issuer.
	if req.Name != "" {
		if _, err := h.K8s.GetClusterResource(ctx, k8s.ClusterIssuerGVR, req.Name); err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: fmt.Sprintf("no certificate issuer named %q", req.Name)})
			return
		}
	}

	if err := h.patchVestaConfig(ctx, map[string]interface{}{"clusterIssuer": req.Name}, "clusterIssuer"); err != nil {
		respondConfigError(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"default": req.Name})
	h.auditLog(c, "ssl_provider_set_default", "ssl_provider", req.Name, req.Name, "", "",
		map[string]interface{}{"clusterIssuer": req.Name})
}

// instanceDefaultIssuer reads VestaConfig.spec.clusterIssuer. A missing config is not an
// error — it just means no default is set.
func (h *Handler) instanceDefaultIssuer(ctx context.Context) string {
	cfg, err := h.K8s.GetClusterResource(ctx, k8s.VestaConfigGVR, vestaConfigName)
	if err != nil {
		return ""
	}
	issuer, _, _ := unstructured.NestedString(cfg.Object, "spec", "clusterIssuer")
	return issuer
}

// appsReferencingIssuer finds every app that names this issuer, at app level or in any
// environment override, so deleting one can say what it would break.
func (h *Handler) appsReferencingIssuer(ctx context.Context, name string) ([]string, error) {
	list, err := h.K8s.ListResources(ctx, k8s.VestaAppGVR, vestaSystemNS, "")
	if err != nil {
		return nil, err
	}

	var refs []string
	for i := range list.Items {
		app := list.Items[i].Object

		if issuer, _, _ := unstructured.NestedString(app, "spec", "ingress", "clusterIssuer"); issuer == name {
			refs = append(refs, list.Items[i].GetName())
			continue
		}

		envs, _, _ := unstructured.NestedSlice(app, "spec", "environments")
		for _, e := range envs {
			env, ok := e.(map[string]interface{})
			if !ok {
				continue
			}
			if issuer, _, _ := unstructured.NestedString(env, "ingress", "clusterIssuer"); issuer == name {
				refs = append(refs, list.Items[i].GetName())
				break
			}
		}
	}

	sort.Strings(refs)
	return refs, nil
}

// auditMeta records what a provider was set to, deliberately excluding every credential
// field — the audit log is read by more people than can read Secrets.
func auditMeta(spec services.ProviderSpec) map[string]interface{} {
	solver := "http01"
	if spec.DNSProvider != "" {
		solver = "dns01:" + spec.DNSProvider
	}
	return map[string]interface{}{
		"kind":   spec.Kind,
		"solver": solver,
		"email":  spec.Email,
	}
}
