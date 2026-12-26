package handlers

import (
	"context"
	"log"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kubernetes.getvesta.sh/api/internal/k8s"
)

// appDomains lists every hostname each app answers on, by app name, so that apps can be
// found by one. It follows the operator's reconcileIngress: an environment's own domains,
// else the platform's hostname pattern, else the app's domain. Redirected ones count too.
//
// Hostnames made from the pattern are left out when the platform settings cannot be read;
// that is no reason to fail the list of apps.
func (h *Handler) appDomains(ctx context.Context, apps []unstructured.Unstructured) map[string][]string {
	template, base := "", ""
	if cfg, err := h.vestaConfig(ctx); err == nil {
		spec, _, _ := unstructuredNestedMap(cfg.Object, "spec")
		template, base = getNestedString(spec, "domainTemplate"), getNestedString(spec, "domain")
	}

	// An app that declares no environments runs in all of its project's.
	inherited := map[string][]interface{}{}
	if template != "" && slices.ContainsFunc(apps, func(a unstructured.Unstructured) bool {
		envs, _, _ := unstructuredNestedSlice(a.Object, "spec", "environments")
		return len(envs) == 0
	}) {
		list, err := h.K8s.ListResources(ctx, k8s.VestaEnvironmentGVR, vestaSystemNS, "")
		if err != nil {
			log.Printf("[apps] could not list environments to work out hostnames: %v", err)
		} else {
			for _, env := range list.Items {
				project := env.GetLabels()["kubernetes.getvesta.sh/project"]
				inherited[project] = append(inherited[project], map[string]interface{}{"name": env.GetName()})
			}
		}
	}

	out := make(map[string][]string, len(apps))
	for i := range apps {
		name := apps[i].GetName()
		spec, _, _ := unstructuredNestedMap(apps[i].Object, "spec")
		envs, _ := spec["environments"].([]interface{})
		if len(envs) == 0 {
			envs = inherited[getNestedString(spec, "project")]
		}
		if len(envs) == 0 {
			envs = []interface{}{map[string]interface{}{}}
		}
		out[name] = hostnamesOf(name, spec, envs, template, base)
	}
	return out
}

func hostnamesOf(app string, spec map[string]interface{}, envs []interface{}, template, base string) []string {
	out := []string{}
	add := func(hosts ...string) {
		for _, host := range hosts {
			if host = strings.ToLower(strings.TrimSpace(host)); host != "" && !slices.Contains(out, host) {
				out = append(out, host)
			}
		}
	}
	appIngress, _ := spec["ingress"].(map[string]interface{})
	for _, e := range envs {
		env, _ := e.(map[string]interface{})
		ingress, _ := env["ingress"].(map[string]interface{})
		if appIngress == nil && ingress == nil {
			continue
		}
		envName := getNestedString(env, "name")
		own := toStringSlice(ingress["domains"])
		switch domain := getNestedString(ingress, "domain"); {
		case len(own) > 0:
			add(own...)
		case domain != "":
			add(domain)
		case template != "" && envName != "":
			add(strings.NewReplacer("{{app}}", app, "{{env}}", envName, "{{domain}}", base).Replace(template))
		default:
			add(getNestedString(appIngress, "domain"))
		}
		redirects := toStringSlice(ingress["redirectDomains"])
		if len(redirects) == 0 {
			redirects = toStringSlice(appIngress["redirectDomains"])
		}
		add(redirects...)
	}
	return out
}
