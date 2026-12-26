package handlers

import (
	"encoding/json"
	"net/http"
	"sort"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/api/errors"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/rbac"
)

// Which environments an app update reaches.
//
// Everything about an app is in one spec, so the route can only ask for a role in the
// project. Somebody who maintains the project and may only look at production could
// otherwise change production by sending the whole list of environments back.

// appSpecParts is an app's spec split into each environment's own settings and the rest,
// which every environment shares, in a form that compares equal when it means the same.
type appSpecParts struct {
	environments map[string]string
	shared       string
}

// splitAppSpec has to run before the spec is changed: updates write into it in place.
func splitAppSpec(spec map[string]interface{}) (appSpecParts, error) {
	parts := appSpecParts{environments: map[string]string{}}
	raw, err := json.Marshal(spec)
	if err != nil {
		return parts, err
	}
	var plain map[string]interface{} // a copy, and every number of one type
	if err := json.Unmarshal(raw, &plain); err != nil {
		return parts, err
	}
	dropNulls(plain)

	// What the cluster fills in for a field left out. Only defaults the edit form or the
	// API server write back belong here; a difference nobody meant is a refusal nobody
	// understands.
	fillDefault(plain["service"], "type", "ClusterIP")
	fillDefault(plain["image"], "pullPolicy", "IfNotPresent")
	fillDefault(plain["git"], "autoDeployOnPush", false)
	fillDefault(plain["ingress"], "tls", true)
	fillDefault(plain["ingress"], "basicAuth", false)
	fillPortDefaults(plain["service"])
	if sleep, _ := plain["sleep"].(map[string]interface{}); len(sleep) == 1 && sleep["enabled"] == false {
		delete(plain, "sleep") // how the edit form says it was never turned on
	}

	envs, _ := plain["environments"].([]interface{})
	delete(plain, "environments")
	var unnamed []interface{}
	for _, e := range envs {
		env, _ := e.(map[string]interface{})
		name, _ := env["name"].(string)
		if name == "" {
			unnamed = append(unnamed, e)
			continue
		}
		fillDefault(env, "replicas", 1)
		fillPortDefaults(env["service"])
		text, err := json.Marshal(env)
		if err != nil {
			return parts, err
		}
		// Appended, so a second entry of the same name is a change too.
		parts.environments[name] += string(text)
	}
	if unnamed != nil {
		plain["environments"] = unnamed
	}
	text, err := json.Marshal(plain)
	parts.shared = string(text)
	return parts, err
}

// dropNulls removes keys set to null, which is how a client says a field is not set. An
// empty list stays: "no middlewares" is not the same as inheriting them.
func dropNulls(v interface{}) {
	switch v := v.(type) {
	case map[string]interface{}:
		for key, child := range v {
			if child == nil {
				delete(v, key)
				continue
			}
			dropNulls(child)
		}
	case []interface{}:
		for _, child := range v {
			dropNulls(child)
		}
	}
}

func fillDefault(v interface{}, key string, value interface{}) {
	if m, ok := v.(map[string]interface{}); ok {
		if _, set := m[key]; !set {
			m[key] = value
		}
	}
}

func fillPortDefaults(service interface{}) {
	m, _ := service.(map[string]interface{})
	ports, _ := m["ports"].([]interface{})
	for _, port := range ports {
		fillDefault(port, "protocol", "TCP")
	}
}

// changedEnvironments lists the environments that differ. all means something they share
// differs, and with it every environment.
func changedEnvironments(before, after appSpecParts) (names []string, all bool) {
	for name, was := range before.environments {
		if after.environments[name] != was {
			names = append(names, name)
		}
	}
	for name := range after.environments {
		if _, was := before.environments[name]; !was {
			names = append(names, name)
		}
	}
	// An app that lists no environments runs in all of its project's, so starting or
	// ending a list reaches ones it does not mention.
	startsOrEndsList := (len(before.environments) == 0) != (len(after.environments) == 0)
	return names, before.shared != after.shared || startsOrEndsList
}

// checkEnvironmentChanges refuses an update that reaches an environment the caller may not
// change. spec is the app as it would be saved, project the one it was in before.
func (h *Handler) checkEnvironmentChanges(c *gin.Context, project string, before appSpecParts, spec map[string]interface{}) error {
	after, err := splitAppSpec(spec)
	if err != nil {
		return err
	}
	names, all := changedEnvironments(before, after)
	if all {
		names = names[:0]
		for name := range before.environments {
			names = append(names, name)
		}
		for name := range after.environments {
			if _, listed := before.environments[name]; !listed {
				names = append(names, name)
			}
		}
		if len(before.environments) == 0 || len(after.environments) == 0 {
			record, err := h.K8s.GetResource(c.Request.Context(), k8s.VestaProjectGVR, vestaSystemNS, project)
			if err != nil && !errors.IsNotFound(err) {
				return err
			}
			if err == nil {
				projectSpec, _, _ := unstructuredNestedMap(record.Object, "spec")
				names = append(names, specEnvironmentNames(projectSpec)...)
			}
		}
	}
	sort.Strings(names)

	projects := []string{project}
	if moved := getNestedString(spec, "project"); moved != project {
		projects = append(projects, moved) // it starts running there, under the same names
	}
	for _, p := range projects {
		for _, name := range names {
			if h.roleAllowsIn(c, p, name, rbac.ActionWrite) {
				continue
			}
			message := environmentRefusal(p, name, rbac.ActionWrite)
			if all {
				message += ", because this changes settings every environment shares"
			}
			return errRefused{http.StatusForbidden, message}
		}
	}
	return nil
}
