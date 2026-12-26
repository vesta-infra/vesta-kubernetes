package handlers

// awaitingFirstStartAnnotation marks an app that was created stopped and has never been
// started. The operator matches it by name and holds the app's cron jobs while it is there.
//
// It exists because "stopped" alone does not hold cron jobs, and apps stopped before this
// may depend on theirs still running.
const awaitingFirstStartAnnotation = "kubernetes.getvesta.sh/awaiting-first-start"

// createStopped makes a new app wait for someone to start it.
func createStopped(app map[string]interface{}) {
	app["spec"].(map[string]interface{})["desiredState"] = "stopped"
	app["metadata"].(map[string]interface{})["annotations"] = map[string]interface{}{
		awaitingFirstStartAnnotation: "true",
	}
}

// withoutIngress drops an app's hostnames, certificates and routing, at app level and in
// every environment. Two apps answering on one hostname would take each other's traffic.
func withoutIngress(spec map[string]interface{}) {
	delete(spec, "ingress")
	envs, _ := spec["environments"].([]interface{})
	kept := make([]interface{}, len(envs))
	for i, raw := range envs {
		kept[i] = raw
		env, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		c := make(map[string]interface{}, len(env))
		for k, v := range env {
			if k != "ingress" {
				c[k] = v
			}
		}
		kept[i] = c
	}
	if envs != nil {
		spec["environments"] = kept
	}
}

// environmentIngressForClone is the ingress a cloned environment gets inside an app.
//
// Normally none. But an environment with no hostname of its own uses the app-level one, so
// where the app has one the clone must say explicitly that it has no hostname; the operator
// reads a list of only blank names as that.
func environmentIngressForClone(appSpec map[string]interface{}) map[string]interface{} {
	ingress, _ := appSpec["ingress"].(map[string]interface{})
	if getNestedString(ingress, "domain") == "" {
		return nil
	}
	return map[string]interface{}{"domains": []interface{}{""}}
}
