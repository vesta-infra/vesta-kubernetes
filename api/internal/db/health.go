package db

import (
	"context"
	"time"
)

// HealthState is where an app in one environment stands while it is, or was just,
// unhealthy. A healthy app has no row.
type HealthState struct {
	Namespace string
	AppID     string
	// Reported is set once the outage has been announced. Since is then when the app came
	// back, if it has; before that it is when the trouble began.
	Reported bool
	Since    *time.Time
}

func (d *DB) ListHealthStates(ctx context.Context) ([]HealthState, error) {
	rows, err := d.QueryContext(ctx, `SELECT namespace, app_id, reported, since FROM health_states`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HealthState
	for rows.Next() {
		var s HealthState
		if err := rows.Scan(&s.Namespace, &s.AppID, &s.Reported, &s.Since); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (d *DB) SaveHealthState(ctx context.Context, s HealthState) error {
	_, err := d.ExecContext(ctx, `
		INSERT INTO health_states (namespace, app_id, reported, since) VALUES ($1, $2, $3, $4)
		ON CONFLICT (namespace, app_id) DO UPDATE SET reported = $3, since = $4`,
		s.Namespace, s.AppID, s.Reported, s.Since)
	return err
}

func (d *DB) DeleteHealthState(ctx context.Context, s HealthState) error {
	_, err := d.ExecContext(ctx, `DELETE FROM health_states WHERE namespace = $1 AND app_id = $2`, s.Namespace, s.AppID)
	return err
}

// CertificateState is what has been said about a certificate that needs attention. One in
// good order has no row.
type CertificateState struct {
	Namespace string
	AppID     string
	Secret    string
	// Problem is the kind of trouble, and Since when it was first seen.
	Problem string
	Since   time.Time
	// Announced is the last stage announced, or "".
	Announced string
}

func (s CertificateState) Key() string { return s.Namespace + "/" + s.AppID + "/" + s.Secret }

func (d *DB) ListCertificateStates(ctx context.Context) ([]CertificateState, error) {
	rows, err := d.QueryContext(ctx, `SELECT namespace, app_id, secret, problem, since, announced FROM certificate_states`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CertificateState
	for rows.Next() {
		var s CertificateState
		if err := rows.Scan(&s.Namespace, &s.AppID, &s.Secret, &s.Problem, &s.Since, &s.Announced); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (d *DB) SaveCertificateState(ctx context.Context, s CertificateState) error {
	_, err := d.ExecContext(ctx, `
		INSERT INTO certificate_states (namespace, app_id, secret, problem, since, announced) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (namespace, app_id, secret) DO UPDATE SET problem = $4, since = $5, announced = $6`,
		s.Namespace, s.AppID, s.Secret, s.Problem, s.Since, s.Announced)
	return err
}

func (d *DB) DeleteCertificateState(ctx context.Context, s CertificateState) error {
	_, err := d.ExecContext(ctx, `DELETE FROM certificate_states WHERE namespace = $1 AND app_id = $2 AND secret = $3`,
		s.Namespace, s.AppID, s.Secret)
	return err
}
