package db

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"time"
)

// ConfigSource is a folder in a git repository that describes some of a project's apps.
type ConfigSource struct {
	ID           string `json:"id"`
	ProjectID    string `json:"projectId"`
	ConnectionID string `json:"connectionId"`
	Provider     string `json:"provider"`
	Host         string `json:"host"`
	Repository   string `json:"repository"`
	Branch       string `json:"branch"`
	Path         string `json:"path"`
	// AutoSync applies an app as soon as its description in git changes. Prune deletes an
	// app when its description is removed.
	AutoSync bool `json:"autoSync"`
	Prune    bool `json:"prune"`

	// CommitSHA is the newest commit read, and Desired what it asks for. Applied is what git
	// asked for when each app was last synced, and is how a setting removed from git is told
	// apart from one that was never there.
	CommitSHA string          `json:"commit"`
	Desired   json.RawMessage `json:"-"`
	Applied   json.RawMessage `json:"-"`
	Error     string          `json:"error"`
	CheckedAt *time.Time      `json:"checkedAt"`
	SyncedSHA string          `json:"syncedCommit"`
	SyncedAt  *time.Time      `json:"syncedAt"`
	CreatedAt time.Time       `json:"createdAt"`
}

// LockKey is the advisory lock that keeps two syncs of one source from overlapping.
func (s ConfigSource) LockKey() int64 {
	h := fnv.New64a()
	h.Write([]byte("config-source/" + s.ID))
	return int64(h.Sum64())
}

const configSourceColumns = `id, project_id, connection_id, provider, host, repository, branch, path, auto_sync, prune,
	commit_sha, desired, applied, error, checked_at, synced_sha, synced_at, created_at`

func scanConfigSource(scan func(...interface{}) error) (ConfigSource, error) {
	var s ConfigSource
	err := scan(&s.ID, &s.ProjectID, &s.ConnectionID, &s.Provider, &s.Host, &s.Repository, &s.Branch, &s.Path, &s.AutoSync, &s.Prune,
		&s.CommitSHA, &s.Desired, &s.Applied, &s.Error, &s.CheckedAt, &s.SyncedSHA, &s.SyncedAt, &s.CreatedAt)
	return s, err
}

// ListConfigSources returns a project's sources, or every project's for "".
func (d *DB) ListConfigSources(ctx context.Context, projectID string) ([]ConfigSource, error) {
	rows, err := d.QueryContext(ctx, `SELECT `+configSourceColumns+` FROM config_sources
		WHERE $1 = '' OR project_id = $1 ORDER BY created_at, id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConfigSource{}
	for rows.Next() {
		s, err := scanConfigSource(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// GetConfigSource returns sql.ErrNoRows for one that is not in that project.
func (d *DB) GetConfigSource(ctx context.Context, projectID, id string) (ConfigSource, error) {
	return scanConfigSource(d.QueryRowContext(ctx, `SELECT `+configSourceColumns+` FROM config_sources
		WHERE project_id = $1 AND id::text = $2`, projectID, id).Scan)
}

// CreateConfigSource reports false when the project already has this very source.
func (d *DB) CreateConfigSource(ctx context.Context, s *ConfigSource) (bool, error) {
	rows, err := d.QueryContext(ctx, `
		INSERT INTO config_sources (project_id, connection_id, provider, host, repository, branch, path, auto_sync, prune)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT DO NOTHING RETURNING `+configSourceColumns,
		s.ProjectID, s.ConnectionID, s.Provider, s.Host, s.Repository, s.Branch, s.Path, s.AutoSync, s.Prune)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	*s, err = scanConfigSource(rows.Scan)
	return err == nil, err
}

func (d *DB) SetConfigSourceOptions(ctx context.Context, s ConfigSource) error {
	_, err := d.ExecContext(ctx, `UPDATE config_sources SET auto_sync = $2, prune = $3 WHERE id = $1`, s.ID, s.AutoSync, s.Prune)
	return err
}

// SaveConfigSourceState records what a check or a sync found, and leaves the options alone:
// someone may have changed them meanwhile.
func (d *DB) SaveConfigSourceState(ctx context.Context, s ConfigSource) error {
	orEmpty := func(b json.RawMessage) string {
		if len(b) == 0 {
			return "{}"
		}
		return string(b)
	}
	_, err := d.ExecContext(ctx, `UPDATE config_sources SET commit_sha = $2, desired = $3, applied = $4, error = $5,
		checked_at = $6, synced_sha = $7, synced_at = $8 WHERE id = $1`,
		s.ID, s.CommitSHA, orEmpty(s.Desired), orEmpty(s.Applied), s.Error, s.CheckedAt, s.SyncedSHA, s.SyncedAt)
	return err
}

func (d *DB) DeleteConfigSource(ctx context.Context, id string) error {
	_, err := d.ExecContext(ctx, `DELETE FROM config_sources WHERE id = $1`, id)
	return err
}

func (d *DB) DeleteProjectConfigSources(ctx context.Context, projectID string) error {
	_, err := d.ExecContext(ctx, `DELETE FROM config_sources WHERE project_id = $1`, projectID)
	return err
}
