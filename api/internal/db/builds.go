package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

type Build struct {
	ID           string     `json:"id"`
	AppID        string     `json:"appId"`
	ProjectID    string     `json:"projectId"`
	Environment  string     `json:"environment"`
	Status       string     `json:"status"`
	Strategy     string     `json:"strategy"`
	CommitSHA    string     `json:"commitSha"`
	Branch       string     `json:"branch"`
	Repository   string     `json:"repository"`
	Image        string     `json:"image"`
	JobName      string     `json:"jobName"`
	TriggeredBy  string     `json:"triggeredBy"`
	StartedAt    *time.Time `json:"startedAt,omitempty"`
	FinishedAt   *time.Time `json:"finishedAt,omitempty"`
	DurationMs   int        `json:"durationMs"`
	ErrorMessage string     `json:"errorMessage,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
}

type BuildFilter struct {
	AppID     string
	ProjectID string
	Status    string
	Limit     int
	Offset    int
}

func (d *DB) InsertBuild(ctx context.Context, b Build) (string, error) {
	var id string
	err := d.QueryRowContext(ctx,
		`INSERT INTO builds (app_id, project_id, environment, status, strategy, commit_sha, branch, repository, image, job_name, triggered_by)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) RETURNING id`,
		b.AppID, b.ProjectID, b.Environment, b.Status, b.Strategy, b.CommitSHA,
		b.Branch, b.Repository, b.Image, b.JobName, b.TriggeredBy,
	).Scan(&id)
	return id, err
}

func (d *DB) GetBuild(ctx context.Context, id string) (*Build, error) {
	var b Build
	var startedAt, finishedAt sql.NullTime
	err := d.QueryRowContext(ctx,
		`SELECT id, app_id, project_id, environment, status, strategy, commit_sha, branch, repository, image, job_name, triggered_by, started_at, finished_at, duration_ms, error_message, created_at
		 FROM builds WHERE id = $1`, id,
	).Scan(&b.ID, &b.AppID, &b.ProjectID, &b.Environment, &b.Status, &b.Strategy,
		&b.CommitSHA, &b.Branch, &b.Repository, &b.Image, &b.JobName, &b.TriggeredBy,
		&startedAt, &finishedAt, &b.DurationMs, &b.ErrorMessage, &b.CreatedAt)
	if err != nil {
		return nil, err
	}
	if startedAt.Valid {
		b.StartedAt = &startedAt.Time
	}
	if finishedAt.Valid {
		b.FinishedAt = &finishedAt.Time
	}
	return &b, nil
}

// UpdateBuildStatus moves a build along. A build that has already finished is left as it is:
// the watcher outlives a cancelled build's Job and would otherwise report it as timed out.
//
// It reports whether the build moved. During a rolling upgrade two API processes watch the
// same build, and that is how exactly one of them gets to announce the outcome.
func (d *DB) UpdateBuildStatus(ctx context.Context, id, status string, errorMsg string) (bool, error) {
	set := `status = $2, error_message = $3`
	switch status {
	case "running":
		set += `, started_at = now()`
	case "success", "failed", "cancelled":
		set += `, finished_at = now(),
		         duration_ms = EXTRACT(EPOCH FROM (now() - COALESCE(started_at, created_at)))::int * 1000`
	}
	res, err := d.ExecContext(ctx,
		`UPDATE builds SET `+set+` WHERE id = $1 AND status IN ('pending', 'running')`, id, status, errorMsg)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// OpenBuilds lists builds that have not finished, oldest first.
func (d *DB) OpenBuilds(ctx context.Context) ([]Build, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT id, app_id, project_id, environment, status, commit_sha, branch, repository, image, job_name, triggered_by, created_at
		 FROM builds WHERE status IN ('pending', 'running') ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("query open builds: %w", err)
	}
	defer rows.Close()

	var builds []Build
	for rows.Next() {
		var b Build
		if err := rows.Scan(&b.ID, &b.AppID, &b.ProjectID, &b.Environment, &b.Status, &b.CommitSHA,
			&b.Branch, &b.Repository, &b.Image, &b.JobName, &b.TriggeredBy, &b.CreatedAt); err != nil {
			return nil, err
		}
		builds = append(builds, b)
	}
	return builds, rows.Err()
}

// BuildSuperseded reports whether something newer than this build has reached its
// environment: a later build, or a deploy, rollback or scheduled deploy made after this one's Job finished.
func (d *DB) BuildSuperseded(ctx context.Context, b Build, finishedAt time.Time) (bool, error) {
	var superseded bool
	err := d.QueryRowContext(ctx,
		`SELECT EXISTS (
			SELECT 1 FROM builds
			WHERE app_id = $1 AND environment = $2 AND id <> $3 AND status = 'success' AND created_at > $4
		 ) OR EXISTS (
			SELECT 1 FROM audit_log
			WHERE resource_type = 'app' AND resource_id = $1 AND environment = $2
			  AND action IN ('deploy', 'rollback') AND created_at >= $5
		 ) OR EXISTS (
			SELECT 1 FROM scheduled_deployments
			WHERE app_id = $1 AND environment IN ($2, '') AND status = 'completed' AND scheduled_at >= $5
		 )`,
		b.AppID, b.Environment, b.ID, b.CreatedAt, finishedAt).Scan(&superseded)
	return superseded, err
}

func (d *DB) ListBuilds(ctx context.Context, f BuildFilter) ([]Build, int, error) {
	where := []string{}
	args := []interface{}{}
	idx := 1

	if f.AppID != "" {
		where = append(where, fmt.Sprintf("app_id = $%d", idx))
		args = append(args, f.AppID)
		idx++
	}
	if f.ProjectID != "" {
		where = append(where, fmt.Sprintf("project_id = $%d", idx))
		args = append(args, f.ProjectID)
		idx++
	}
	if f.Status != "" {
		where = append(where, fmt.Sprintf("status = $%d", idx))
		args = append(args, f.Status)
		idx++
	}

	whereClause := ""
	if len(where) > 0 {
		whereClause = "WHERE " + strings.Join(where, " AND ")
	}

	var total int
	err := d.QueryRowContext(ctx, "SELECT COUNT(*) FROM builds "+whereClause, args...).Scan(&total)
	if err != nil {
		return nil, 0, fmt.Errorf("count builds: %w", err)
	}

	if f.Limit <= 0 {
		f.Limit = 50
	}
	if f.Limit > 200 {
		f.Limit = 200
	}

	query := fmt.Sprintf(
		`SELECT id, app_id, project_id, environment, status, strategy, commit_sha, branch, repository, image, job_name, triggered_by, started_at, finished_at, duration_ms, error_message, created_at
		 FROM builds %s ORDER BY created_at DESC LIMIT $%d OFFSET $%d`,
		whereClause, idx, idx+1,
	)
	args = append(args, f.Limit, f.Offset)

	rows, err := d.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("query builds: %w", err)
	}
	defer rows.Close()

	builds := []Build{}
	for rows.Next() {
		var b Build
		var startedAt, finishedAt sql.NullTime
		err := rows.Scan(&b.ID, &b.AppID, &b.ProjectID, &b.Environment, &b.Status, &b.Strategy,
			&b.CommitSHA, &b.Branch, &b.Repository, &b.Image, &b.JobName, &b.TriggeredBy,
			&startedAt, &finishedAt, &b.DurationMs, &b.ErrorMessage, &b.CreatedAt)
		if err != nil {
			return nil, 0, err
		}
		if startedAt.Valid {
			b.StartedAt = &startedAt.Time
		}
		if finishedAt.Valid {
			b.FinishedAt = &finishedAt.Time
		}
		builds = append(builds, b)
	}
	return builds, total, nil
}
