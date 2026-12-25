package services

import (
	"fmt"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/k8s"
)

// reading is a rule's metric for one app in one environment. Problem explains why there is no
// value; an unknown is never treated as zero, or a missing metrics-server would look like an
// idle app.
type reading struct {
	Value   float64
	Problem string
}

// breaches reports whether a value meets a rule's condition.
func breaches(value float64, operator string, threshold float64) bool {
	switch operator {
	case ">":
		return value > threshold
	case "<":
		return value < threshold
	case ">=":
		return value >= threshold
	case "<=":
		return value <= threshold
	case "=":
		return value == threshold
	}
	return false
}

// stepAlert moves one alert forward: from quiet, to waiting out the rule's duration, to
// firing, and back. It returns the new state and the event to announce, if any.
func stepAlert(rule db.AlertRule, prev db.AlertState, r reading, now time.Time) (db.AlertState, EventType) {
	next := prev
	next.Problem = r.Problem
	if r.Problem != "" {
		// Not knowing is no reason to say it recovered. A wait in progress starts over,
		// because the condition can no longer be said to have held throughout.
		if !prev.Firing {
			next.BreachingSince = nil
		}
		return next, ""
	}

	if !breaches(r.Value, rule.Operator, rule.Threshold) {
		next.BreachingSince, next.Firing = nil, false
		if prev.Firing {
			return next, EventAlertResolved
		}
		return next, ""
	}

	if next.BreachingSince == nil {
		next.BreachingSince = &now
	}
	if !prev.Firing && now.Sub(*next.BreachingSince) >= time.Duration(rule.DurationSeconds)*time.Second {
		next.Firing = true
		return next, EventAlertFired
	}
	return next, ""
}

var metricNames = map[string]string{
	"cpu":             "CPU usage",
	"memory":          "Memory usage",
	"restarts":        "Pod restarts",
	"replicas":        "Ready replicas",
	"http_error_rate": "HTTP error rate",
}

func formatMetric(metric string, v float64) string {
	s := strconv.FormatFloat(v, 'f', -1, 64)
	switch metric {
	case "cpu", "memory", "http_error_rate":
		if v != float64(int64(v)) {
			s = strconv.FormatFloat(v, 'f', 1, 64)
		}
		return s + "%"
	}
	return s
}

func alertMessage(rule db.AlertRule, event EventType, app, env string, value float64) string {
	name, now := metricNames[rule.Metric], formatMetric(rule.Metric, value)
	if event == EventAlertResolved {
		return fmt.Sprintf("Resolved: %s. %s of %s in %s is back to %s", rule.Name, name, app, env, now)
	}
	return fmt.Sprintf("%s: %s of %s in %s is %s (rule: %s %s for %s)", rule.Name, name, app, env, now,
		rule.Operator, formatMetric(rule.Metric, rule.Threshold), time.Duration(rule.DurationSeconds)*time.Second)
}

// utilization is usage as a percentage of the limit, or of the request when no limit is set:
// the same figure as the app's Metrics tab.
func utilization(metric string, pods []corev1.Pod, usage map[string]k8s.PodMetricsUsage) reading {
	name := corev1.ResourceCPU
	if metric == "memory" {
		name = corev1.ResourceMemory
	}
	var used, limit, request float64
	measured := false
	for i := range pods {
		u, ok := usage[pods[i].Name]
		if !ok {
			continue // too new to have been measured
		}
		measured = true
		if metric == "memory" {
			used += float64(k8s.ParseMemBytes(u.Memory))
		} else {
			used += float64(k8s.ParseCPUNano(u.CPU)) / 1e9
		}
		for _, c := range pods[i].Spec.Containers {
			if q, ok := c.Resources.Limits[name]; ok {
				limit += q.AsApproximateFloat64()
			}
			if q, ok := c.Resources.Requests[name]; ok {
				request += q.AsApproximateFloat64()
			}
		}
	}
	switch {
	case !measured:
		return reading{Problem: "no usage figures for its pods yet"}
	case limit > 0:
		return reading{Value: used / limit * 100}
	case request > 0:
		return reading{Value: used / request * 100}
	}
	return reading{Problem: "the app has no " + string(name) + " request or limit to measure against"}
}

func restartCount(pods []corev1.Pod) float64 {
	n := int32(0)
	for i := range pods {
		for _, cs := range pods[i].Status.ContainerStatuses {
			n += cs.RestartCount
		}
	}
	return float64(n)
}

// errorRateQuery is the share of requests answered with 4xx or 5xx over five minutes, as on
// the app's Metrics tab, for either ingress controller.
//
// The `or vector(0)` matters: with no errors there is no error series, and without it a
// healthy app would read as unknown and an alert could never resolve.
func errorRateQuery(namespace, app string) string {
	rate := func(series, selector string) string {
		return fmt.Sprintf(`sum(rate(%s{%s}[5m]))`, series, selector)
	}
	share := func(series, code, a, b string) string {
		return fmt.Sprintf(`(%s or %s or vector(0)) / (%s or %s) * 100`,
			rate(series, a+","+code), rate(series, b+","+code), rate(series, a), rate(series, b))
	}
	// The port is the last part of Traefik's service name. Matching anything there would
	// count "api-v2" towards "api".
	svc := fmt.Sprintf(`"%s-%s-[^-]+@kubernetes"`, namespace, app)
	return share("traefik_service_requests_total", `code=~"[45].."`, `exported_service=~`+svc, `service=~`+svc) +
		" or " +
		share("nginx_ingress_controller_requests", `status=~"[45].."`,
			fmt.Sprintf(`exported_namespace="%s",ingress="%s"`, namespace, app),
			fmt.Sprintf(`namespace="%s",ingress="%s"`, namespace, app))
}
