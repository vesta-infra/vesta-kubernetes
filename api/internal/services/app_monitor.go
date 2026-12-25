package services

import (
	"context"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/k8s"
)

const (
	monitorInterval = 30 * time.Second
	monitorTimeout  = 2 * time.Minute

	appLabel     = "kubernetes.getvesta.sh/app"
	projectLabel = "kubernetes.getvesta.sh/project"
	cronjobLabel = "kubernetes.getvesta.sh/cronjob"
)

type monitorStore interface {
	ListEnabledAlertRules(ctx context.Context) ([]db.AlertRule, error)
	ListAlertStates(ctx context.Context) ([]db.AlertState, error)
	SaveAlertState(ctx context.Context, s db.AlertState) error
	DeleteAlertState(ctx context.Context, s db.AlertState) error
	MarkAlertTriggered(ctx context.Context, id string) error
	RolloutOutcomes(ctx context.Context) (map[string]db.Rollout, error)
	RecordRollout(ctx context.Context, namespace, app, revision, outcome string) (bool, error)
	ListHealthStates(ctx context.Context) ([]db.HealthState, error)
	SaveHealthState(ctx context.Context, s db.HealthState) error
	DeleteHealthState(ctx context.Context, s db.HealthState) error
}

type eventSender interface {
	Send(ctx context.Context, event NotificationEvent)
}

// AppMonitor announces failed deploys and unhealthy apps, and evaluates alert rules.
//
// It watches the Deployments themselves rather than hooking each way of deploying, so a
// deploy from the UI, the API, a push, a schedule or a rollback is covered alike. What it has
// already announced is kept in the database, so restarting the API neither repeats nor
// forgets anything.
type AppMonitor struct {
	store  monitorStore
	k8s    *k8s.Client
	notify eventSender
	// lock keeps this to one API replica at a time.
	lock func(ctx context.Context) (bool, func(), error)
	// prometheus finds the Prometheus URL, or "".
	prometheus func(ctx context.Context) string
	now        func() time.Time
}

func NewAppMonitor(database *db.DB, kc *k8s.Client, notifier *Notifier, sweeper *SleepSweeper) *AppMonitor {
	return &AppMonitor{
		store: database, k8s: kc, notify: notifier, prometheus: sweeper.prometheusURL, now: time.Now,
		lock: func(ctx context.Context) (bool, func(), error) {
			return database.TryAdvisoryLock(ctx, db.AdvisoryLockAppMonitor)
		},
	}
}

func (m *AppMonitor) Start(ctx context.Context) {
	ticker := time.NewTicker(monitorInterval)
	defer ticker.Stop()
	log.Println("[monitor] watching deploys, app health and alert rules")
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pass, cancel := context.WithTimeout(ctx, monitorTimeout)
			if err := m.check(pass); err != nil && ctx.Err() == nil {
				log.Printf("[monitor] %v", err)
			}
			cancel()
		}
	}
}

// workload is one app in one environment.
type workload struct {
	project, env string
	deploy       *appsv1.Deployment
	pods         []corev1.Pod
}

func (w workload) app() string { return w.deploy.Name }
func (w workload) key() string { return w.deploy.Namespace + "/" + w.deploy.Name }

func (m *AppMonitor) check(ctx context.Context) error {
	locked, release, err := m.lock(ctx)
	if err != nil || !locked {
		return err
	}
	defer release()

	workloads, err := m.workloads(ctx)
	if err != nil {
		return err
	}
	if err := m.checkRollouts(ctx, workloads); err != nil {
		log.Printf("[monitor] checking deploys: %v", err)
	}
	// After the deploys, so that a failed deploy is not also announced as an outage.
	if err := m.checkHealth(ctx, workloads); err != nil {
		log.Printf("[monitor] checking health: %v", err)
	}
	return m.checkAlerts(ctx, workloads)
}

func (m *AppMonitor) workloads(ctx context.Context) ([]workload, error) {
	deploys, err := m.k8s.Clientset.AppsV1().Deployments("").List(ctx, metav1.ListOptions{LabelSelector: appLabel})
	if err != nil {
		return nil, fmt.Errorf("listing deployments: %w", err)
	}
	pods, err := m.k8s.Clientset.CoreV1().Pods("").List(ctx, metav1.ListOptions{LabelSelector: appLabel + ",!" + cronjobLabel})
	if err != nil {
		return nil, fmt.Errorf("listing pods: %w", err)
	}

	byApp := map[string][]corev1.Pod{}
	for _, p := range pods.Items {
		// Pods on their way out, or finished, say nothing about the app as it is now.
		if p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		key := p.Namespace + "/" + p.Labels[appLabel]
		byApp[key] = append(byApp[key], p)
	}

	var out []workload
	for i := range deploys.Items {
		d := &deploys.Items[i]
		project := d.Labels[projectLabel]
		env, ok := strings.CutPrefix(d.Namespace, project+"-")
		if project == "" || !ok || d.Labels[appLabel] != d.Name {
			continue
		}
		out = append(out, workload{project: project, env: env, deploy: d, pods: byApp[d.Namespace+"/"+d.Name]})
	}
	return out, nil
}

func (m *AppMonitor) checkRollouts(ctx context.Context, workloads []workload) error {
	judged, err := m.store.RolloutOutcomes(ctx)
	if err != nil {
		return err
	}
	for _, w := range workloads {
		revision := rolloutRevision(w.deploy)
		if judged[w.key()].Revision == revision {
			continue
		}
		outcome, reason := judgeRollout(w.deploy, w.pods, m.now())
		if outcome == "" {
			continue
		}
		recorded, err := m.store.RecordRollout(ctx, w.deploy.Namespace, w.app(), revision, outcome)
		if err != nil {
			return err
		}
		if !recorded || outcome != rolloutFailed {
			continue
		}
		m.notify.Send(ctx, NotificationEvent{
			Type: EventDeployFailed, ProjectID: w.project, AppID: w.app(), Environment: w.env, Image: firstImage(w.deploy.Spec.Template.Spec),
			Message: fmt.Sprintf("Deploy of %s to %s failed: %s", w.app(), w.env, reason),
		})
	}
	return nil
}

func (m *AppMonitor) checkAlerts(ctx context.Context, workloads []workload) error {
	rules, err := m.store.ListEnabledAlertRules(ctx)
	if err != nil {
		return fmt.Errorf("listing alert rules: %w", err)
	}
	saved, err := m.store.ListAlertStates(ctx)
	if err != nil {
		return fmt.Errorf("listing alert states: %w", err)
	}
	states := map[string]db.AlertState{}
	for _, s := range saved {
		states[s.Key()] = s
	}

	usage := map[string]usageResult{}
	for _, rule := range rules {
		for _, w := range workloads {
			if rule.ProjectID != w.project || (rule.AppID != "" && rule.AppID != w.app()) || (rule.Environment != "" && rule.Environment != w.env) {
				continue
			}
			// Stopped or asleep on purpose. Its state is dropped below, without announcing a
			// recovery that did not happen.
			if w.deploy.Spec.Replicas != nil && *w.deploy.Spec.Replicas == 0 {
				continue
			}

			id := db.AlertState{RuleID: rule.ID, AppID: w.app(), Environment: w.env}
			prev, had := states[id.Key()]
			if !had {
				prev = id
			}
			delete(states, id.Key())

			r := m.read(ctx, rule.Metric, w, usage)
			next, event := stepAlert(rule, prev, r, m.now())
			if err := m.saveState(ctx, prev, next, had); err != nil {
				return fmt.Errorf("saving alert state: %w", err)
			}
			if event == "" {
				continue
			}
			if event == EventAlertFired {
				if err := m.store.MarkAlertTriggered(ctx, rule.ID); err != nil {
					log.Printf("[monitor] recording that %q fired: %v", rule.Name, err)
				}
			}
			m.notify.Send(ctx, NotificationEvent{
				Type: event, ProjectID: w.project, AppID: w.app(), Environment: w.env,
				Message: alertMessage(rule, event, w.app(), w.env, r.Value),
				Extra: map[string]interface{}{
					"rule": rule.Name, "metric": rule.Metric, "operator": rule.Operator,
					"threshold": rule.Threshold, "value": r.Value,
				},
			})
		}
	}

	// What is left belongs to apps that are gone, stopped, or no longer covered by a rule.
	for _, s := range states {
		if err := m.store.DeleteAlertState(ctx, s); err != nil {
			return fmt.Errorf("clearing alert state: %w", err)
		}
	}
	return nil
}

// saveState writes only on a change, so a quiet instance does not write every pass.
func (m *AppMonitor) saveState(ctx context.Context, prev, next db.AlertState, had bool) error {
	quiet := next.BreachingSince == nil && !next.Firing && next.Problem == ""
	if quiet {
		if !had {
			return nil
		}
		return m.store.DeleteAlertState(ctx, next)
	}
	if had && prev == next {
		return nil
	}
	return m.store.SaveAlertState(ctx, next)
}

type usageResult struct {
	pods map[string]k8s.PodMetricsUsage
	err  error
}

func (m *AppMonitor) read(ctx context.Context, metric string, w workload, usage map[string]usageResult) reading {
	switch metric {
	case "replicas":
		return reading{Value: float64(w.deploy.Status.ReadyReplicas)}
	case "restarts":
		return reading{Value: restartCount(w.pods)}
	case "cpu", "memory":
		ns := w.deploy.Namespace
		u, ok := usage[ns]
		if !ok {
			u.pods, u.err = m.k8s.GetPodMetrics(ctx, ns, appLabel)
			usage[ns] = u
		}
		if u.err != nil {
			return reading{Problem: "CPU and memory figures are unavailable; is metrics-server installed?"}
		}
		return utilization(metric, w.pods, u.pods)
	case "http_error_rate":
		return m.errorRate(ctx, w)
	}
	return reading{Problem: "unknown metric " + metric}
}

func (m *AppMonitor) errorRate(ctx context.Context, w workload) reading {
	url := m.prometheus(ctx)
	if url == "" {
		return reading{Problem: "no Prometheus was found in the cluster"}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	end := m.now()
	result, err := m.k8s.QueryPrometheusRange(ctx, url, errorRateQuery(w.deploy.Namespace, w.app()), end.Add(-time.Minute), end, time.Minute)
	if err != nil {
		return reading{Problem: "Prometheus did not answer"}
	}
	for _, series := range result.Results {
		if len(series.Values) == 0 {
			continue
		}
		v, err := strconv.ParseFloat(series.Values[len(series.Values)-1].Value, 64)
		if err != nil {
			continue
		}
		if math.IsNaN(v) { // no requests at all, so no failed ones
			v = 0
		}
		return reading{Value: v}
	}
	return reading{Problem: "Prometheus has no request figures for this app"}
}
