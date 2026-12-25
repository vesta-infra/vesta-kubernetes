package db

import (
	"context"
	"database/sql"
	"time"
)

type AlertRule struct {
	ID              string     `json:"id"`
	ProjectID       string     `json:"projectId"`
	AppID           string     `json:"appId"`
	Name            string     `json:"name"`
	Metric          string     `json:"metric"`
	Operator        string     `json:"operator"`
	Threshold       float64    `json:"threshold"`
	DurationSeconds int        `json:"durationSeconds"`
	Environment     string     `json:"environment"`
	Enabled         bool       `json:"enabled"`
	LastTriggeredAt *time.Time `json:"lastTriggeredAt,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`

	// Firing lists where the rule is firing now, as "app in environment", and Problem says
	// why it cannot be checked. Both are filled in by the handler.
	Firing  []string `json:"firing,omitempty"`
	Problem string   `json:"problem,omitempty"`
}

func (d *DB) CreateAlertRule(ctx context.Context, rule *AlertRule) (*AlertRule, error) {
	r := &AlertRule{}
	err := d.QueryRowContext(ctx,
		`INSERT INTO alert_rules (project_id, app_id, name, metric, operator, threshold, duration_seconds, environment, enabled)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 RETURNING id, project_id, app_id, name, metric, operator, threshold, duration_seconds, environment, enabled, last_triggered_at, created_at`,
		rule.ProjectID, rule.AppID, rule.Name, rule.Metric, rule.Operator, rule.Threshold, rule.DurationSeconds, rule.Environment, rule.Enabled,
	).Scan(&r.ID, &r.ProjectID, &r.AppID, &r.Name, &r.Metric, &r.Operator, &r.Threshold, &r.DurationSeconds, &r.Environment, &r.Enabled, &r.LastTriggeredAt, &r.CreatedAt)
	return r, err
}

func (d *DB) ListAlertRules(ctx context.Context, projectID string) ([]AlertRule, error) {
	return d.queryAlertRules(ctx, `WHERE project_id = $1 ORDER BY created_at DESC`, projectID)
}

func (d *DB) queryAlertRules(ctx context.Context, where string, args ...interface{}) ([]AlertRule, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT id, project_id, app_id, name, metric, operator, threshold, duration_seconds, environment, enabled, last_triggered_at, created_at
		 FROM alert_rules `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var rules []AlertRule
	for rows.Next() {
		var r AlertRule
		if err := rows.Scan(&r.ID, &r.ProjectID, &r.AppID, &r.Name, &r.Metric, &r.Operator, &r.Threshold, &r.DurationSeconds, &r.Environment, &r.Enabled, &r.LastTriggeredAt, &r.CreatedAt); err != nil {
			return nil, err
		}
		rules = append(rules, r)
	}
	return rules, rows.Err()
}

// UpdateAlertRule turns a project's rule on or off. Off also forgets where it stood, so
// turning it back on starts afresh.
func (d *DB) UpdateAlertRule(ctx context.Context, projectID, id string, enabled bool) error {
	if err := affectedOne(d.ExecContext(ctx,
		`UPDATE alert_rules SET enabled = $3 WHERE id::text = $2 AND project_id = $1`, projectID, id, enabled)); err != nil || enabled {
		return err
	}
	_, err := d.ExecContext(ctx, `DELETE FROM alert_states WHERE rule_id::text = $1`, id)
	return err
}

func (d *DB) DeleteAlertRule(ctx context.Context, projectID, id string) error {
	return affectedOne(d.ExecContext(ctx, `DELETE FROM alert_rules WHERE id::text = $2 AND project_id = $1`, projectID, id))
}

func affectedOne(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (d *DB) MarkAlertTriggered(ctx context.Context, id string) error {
	_, err := d.ExecContext(ctx,
		`UPDATE alert_rules SET last_triggered_at = now() WHERE id = $1`, id)
	return err
}

// ListEnabledAlertRules returns every project's active rules.
func (d *DB) ListEnabledAlertRules(ctx context.Context) ([]AlertRule, error) {
	return d.queryAlertRules(ctx, `WHERE enabled ORDER BY created_at`)
}

// AlertState is where one rule stands for one app in one environment.
type AlertState struct {
	RuleID         string
	AppID          string
	Environment    string
	BreachingSince *time.Time
	Firing         bool
	Problem        string
}

func (s AlertState) Key() string { return s.RuleID + "/" + s.AppID + "/" + s.Environment }

func (d *DB) ListAlertStates(ctx context.Context) ([]AlertState, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT rule_id, app_id, environment, breaching_since, firing, problem FROM alert_states ORDER BY app_id, environment`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AlertState
	for rows.Next() {
		var s AlertState
		if err := rows.Scan(&s.RuleID, &s.AppID, &s.Environment, &s.BreachingSince, &s.Firing, &s.Problem); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SaveAlertState stores a state. A rule deleted or turned off meanwhile is left alone.
func (d *DB) SaveAlertState(ctx context.Context, s AlertState) error {
	_, err := d.ExecContext(ctx, `
		INSERT INTO alert_states (rule_id, app_id, environment, breaching_since, firing, problem)
		SELECT id, $2, $3, $4, $5, $6 FROM alert_rules WHERE id = $1 AND enabled
		ON CONFLICT (rule_id, app_id, environment)
		DO UPDATE SET breaching_since = $4, firing = $5, problem = $6`,
		s.RuleID, s.AppID, s.Environment, s.BreachingSince, s.Firing, s.Problem)
	return err
}

func (d *DB) DeleteAlertState(ctx context.Context, s AlertState) error {
	_, err := d.ExecContext(ctx,
		`DELETE FROM alert_states WHERE rule_id = $1 AND app_id = $2 AND environment = $3`, s.RuleID, s.AppID, s.Environment)
	return err
}

// Rollout is how one version of an app turned out.
type Rollout struct {
	Revision, Outcome string
	DecidedAt         time.Time
}

// RolloutOutcomes returns the last judged version of each app, keyed by namespace/app.
func (d *DB) RolloutOutcomes(ctx context.Context) (map[string]Rollout, error) {
	rows, err := d.QueryContext(ctx, `SELECT namespace, app_id, revision, outcome, decided_at FROM rollout_outcomes`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Rollout{}
	for rows.Next() {
		var ns, app string
		var r Rollout
		if err := rows.Scan(&ns, &app, &r.Revision, &r.Outcome, &r.DecidedAt); err != nil {
			return nil, err
		}
		out[ns+"/"+app] = r
	}
	return out, rows.Err()
}

// RecordRollout stores how a revision turned out, and reports false when it was already
// recorded: the first verdict stands, and whoever wrote it is the one to announce it.
func (d *DB) RecordRollout(ctx context.Context, namespace, app, revision, outcome string) (bool, error) {
	res, err := d.ExecContext(ctx, `
		INSERT INTO rollout_outcomes (namespace, app_id, revision, outcome) VALUES ($1, $2, $3, $4)
		ON CONFLICT (namespace, app_id)
		DO UPDATE SET revision = $3, outcome = $4, decided_at = now()
		WHERE rollout_outcomes.revision <> $3`, namespace, app, revision, outcome)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
