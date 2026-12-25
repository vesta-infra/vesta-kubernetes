package db

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"
)

// These need a real Postgres (see TestMigrateAllowsReauthOnAnExistingDatabase): both bugs
// they cover were statements that compile, look right, and are refused by the server.
func throwawayDB(t *testing.T) *DB {
	t.Helper()
	url := os.Getenv("VESTA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set VESTA_TEST_DATABASE_URL to run this against a throwaway Postgres")
	}
	d, err := New(url)
	if err != nil {
		t.Fatalf("connect and migrate: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func recordDelivery(t *testing.T, d *DB, repo string) string {
	t.Helper()
	// No AppsTriggered: at this point nothing has been matched, which is every delivery.
	id, err := d.InsertWebhookDelivery(context.Background(), WebhookDelivery{
		Provider: "github", Repository: repo, Status: "received", Payload: map[string]interface{}{"ref": "refs/heads/main"}})
	if err != nil {
		t.Fatalf("record a delivery: %v", err)
	}
	return id
}

func deliveriesFor(t *testing.T, d *DB, repo string) []WebhookDelivery {
	t.Helper()
	items, total, err := d.ListWebhookDeliveries(context.Background(), WebhookDeliveryFilter{Repository: repo})
	if err != nil {
		t.Fatal(err)
	}
	if total != len(items) {
		t.Fatalf("total %d but %d items", total, len(items))
	}
	return items
}

func TestWebhookDeliveriesAreRecorded(t *testing.T) {
	d, ctx := throwawayDB(t), context.Background()
	repo := fmt.Sprintf("acme/recorded-%d", time.Now().UnixNano())

	id := recordDelivery(t, d, repo)
	got := deliveriesFor(t, d, repo)
	if len(got) != 1 || got[0].ID != id || got[0].Payload["ref"] != "refs/heads/main" || got[0].AppsTriggered == nil {
		t.Fatalf("listed %+v", got)
	}

	// A refused delivery is updated with no apps either.
	if err := d.UpdateWebhookDelivery(ctx, id, "failed", "invalid signature", nil, 3); err != nil {
		t.Fatalf("mark as failed: %v", err)
	}
	if got := deliveriesFor(t, d, repo)[0]; got.Status != "failed" || got.ProcessingResult != "invalid signature" {
		t.Errorf("after a failure: %+v", got)
	}

	if err := d.UpdateWebhookDelivery(ctx, id, "processed", "deploy triggered", []string{"web"}, 5); err != nil {
		t.Fatal(err)
	}
	if got := deliveriesFor(t, d, repo)[0]; got.Status != "processed" || !reflect.DeepEqual(got.AppsTriggered, []string{"web"}) {
		t.Errorf("after processing: %+v", got)
	}
}

func TestUnsignedDeliveryStaysMarkedOnceProcessed(t *testing.T) {
	d, ctx := throwawayDB(t), context.Background()
	repo := fmt.Sprintf("acme/unsigned-%d", time.Now().UnixNano())
	id := recordDelivery(t, d, repo)
	for _, s := range [][2]string{{"unsigned", "accepted without a signature"}, {"processed", "deploy triggered"}} {
		if err := d.UpdateWebhookDelivery(ctx, id, s[0], s[1], nil, 1); err != nil {
			t.Fatal(err)
		}
	}
	if got := deliveriesFor(t, d, repo)[0]; got.Status != "unsigned" || got.ProcessingResult != "deploy triggered" {
		t.Errorf("got %q / %q", got.Status, got.ProcessingResult)
	}
}

func TestPruneWebhookDeliveriesByAgeAndCount(t *testing.T) {
	d, ctx := throwawayDB(t), context.Background()
	repo := fmt.Sprintf("acme/prune-%d", time.Now().UnixNano())
	var ids []string
	for i := 0; i < 4; i++ {
		id := recordDelivery(t, d, repo)
		// Newest first, and one well past the age limit.
		age := time.Duration(i) * time.Minute
		if i == 3 {
			age = 40 * 24 * time.Hour
		}
		if _, err := d.ExecContext(ctx, `UPDATE webhook_deliveries SET created_at = now() - make_interval(secs => $2) WHERE id = $1`, id, age.Seconds()); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	left := func() (out []string) {
		for _, e := range deliveriesFor(t, d, repo) {
			out = append(out, e.ID)
		}
		return
	}
	if err := d.PruneWebhookDeliveries(ctx, 30*24*time.Hour, 1_000_000); err != nil {
		t.Fatal(err)
	}
	if got := left(); !reflect.DeepEqual(got, ids[:3]) {
		t.Errorf("by age: kept %v, want %v", got, ids[:3])
	}
	if err := d.PruneWebhookDeliveries(ctx, 30*24*time.Hour, 1); err != nil {
		t.Fatal(err)
	}
	if got := left(); !reflect.DeepEqual(got, ids[:1]) {
		t.Errorf("by count: kept %v, want %v", got, ids[:1])
	}
}

func TestBuildStatusLifecycle(t *testing.T) {
	d, ctx := throwawayDB(t), context.Background()
	start := func() string {
		id, err := d.InsertBuild(ctx, Build{AppID: "web", ProjectID: "shop", Environment: "dev", Status: "pending", Strategy: "dockerfile"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM builds WHERE id = $1`, id) })
		return id
	}
	move := func(id, status, msg string) *Build {
		t.Helper()
		if _, err := d.UpdateBuildStatus(ctx, id, status, msg); err != nil {
			t.Fatalf("mark as %s: %v", status, err)
		}
		b, err := d.GetBuild(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	id := start()
	if b := move(id, "running", ""); b.Status != "running" || b.StartedAt == nil || b.FinishedAt != nil {
		t.Errorf("running: %+v", b)
	}
	if b := move(id, "success", ""); b.Status != "success" || b.StartedAt == nil || b.FinishedAt == nil {
		t.Errorf("success: %+v", b)
	}

	// The watcher gives up on a cancelled build's missing Job half an hour later.
	id = start()
	move(id, "running", "")
	move(id, "cancelled", "cancelled by user")
	if b := move(id, "failed", "build timed out after 30 minutes"); b.Status != "cancelled" || b.ErrorMessage != "cancelled by user" {
		t.Errorf("a cancelled build became %q (%s)", b.Status, b.ErrorMessage)
	}

	// One that never got as far as running.
	if b := move(start(), "failed", "no job"); b.Status != "failed" || b.ErrorMessage != "no job" {
		t.Errorf("failed from pending: %+v", b)
	}
}

func TestOnlyOneProcessFinishesABuild(t *testing.T) {
	d, ctx := throwawayDB(t), context.Background()
	id, err := d.InsertBuild(ctx, Build{AppID: "once", ProjectID: "shop", Environment: "dev", Status: "pending", Strategy: "dockerfile", JobName: "build-once"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM builds WHERE id = $1`, id) })

	open := func() bool {
		builds, err := d.OpenBuilds(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range builds {
			if b.ID == id {
				return b.JobName == "build-once" && !b.CreatedAt.IsZero()
			}
		}
		return false
	}
	if !open() {
		t.Error("an unfinished build is not listed as open")
	}
	for i, want := range []bool{true, false} {
		if moved, err := d.UpdateBuildStatus(ctx, id, "success", ""); err != nil || moved != want {
			t.Errorf("finish #%d: moved=%v err=%v, want %v", i+1, moved, err, want)
		}
	}
	if open() {
		t.Error("a finished build is still listed as open")
	}
}

func TestBuildSuperseded(t *testing.T) {
	d, ctx := throwawayDB(t), context.Background()
	finished := time.Now().Add(-10 * time.Minute)
	exec := func(q string, args ...interface{}) {
		t.Helper()
		if _, err := d.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	audit := `INSERT INTO audit_log (action, resource_type, resource_id, environment, created_at) VALUES ($2, 'app', $1, $3, $4)`
	build := `INSERT INTO builds (app_id, project_id, environment, status, strategy, created_at) VALUES ($1, 'shop', $3, $2, 'dockerfile', $4)`
	sched := `INSERT INTO scheduled_deployments (app_id, project_id, environment, status, scheduled_at) VALUES ($1, 'shop', $3, $2, $4)`

	for i, tc := range []struct {
		name, query, value, env string
		at                      time.Time
		want                    bool
	}{
		{"nothing since", "", "", "", time.Time{}, false},
		{"API deploy after it finished", audit, "deploy", "dev", finished.Add(time.Minute), true},
		{"rollback after it finished", audit, "rollback", "dev", finished.Add(time.Minute), true},
		{"API deploy before it finished", audit, "deploy", "dev", finished.Add(-time.Minute), false},
		{"deploy to another environment", audit, "deploy", "prod", finished.Add(time.Minute), false},
		{"restart", audit, "restart", "dev", finished.Add(time.Minute), false},
		{"newer successful build", build, "success", "dev", finished, true},
		{"newer failed build", build, "failed", "dev", finished, false},
		{"older successful build", build, "success", "dev", finished.Add(-time.Hour), false},
		{"scheduled deploy", sched, "completed", "dev", finished.Add(time.Minute), true},
		{"scheduled deploy still to come", sched, "pending", "dev", finished.Add(time.Minute), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := fmt.Sprintf("superseded-%d-%d", time.Now().UnixNano(), i)
			id, err := d.InsertBuild(ctx, Build{AppID: app, ProjectID: "shop", Environment: "dev", Status: "running", Strategy: "dockerfile"})
			if err != nil {
				t.Fatal(err)
			}
			created := finished.Add(-5 * time.Minute)
			exec(`UPDATE builds SET created_at = $2 WHERE id = $1`, id, created)
			t.Cleanup(func() {
				for _, q := range []string{`DELETE FROM builds WHERE app_id = $1`, `DELETE FROM audit_log WHERE resource_id = $1`, `DELETE FROM scheduled_deployments WHERE app_id = $1`} {
					_, _ = d.Exec(q, app)
				}
			})
			if tc.query != "" {
				exec(tc.query, app, tc.value, tc.env, tc.at)
			}
			got, err := d.BuildSuperseded(ctx, Build{ID: id, AppID: app, Environment: "dev", CreatedAt: created}, finished)
			if err != nil || got != tc.want {
				t.Errorf("superseded=%v err=%v, want %v", got, err, tc.want)
			}
		})
	}
}
