package db

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestAlertRulesAndStates(t *testing.T) {
	d, ctx := throwawayDB(t), context.Background()
	project := fmt.Sprintf("p-%d", time.Now().UnixNano())
	rule, err := d.CreateAlertRule(ctx, &AlertRule{ProjectID: project, Name: "n", Metric: "restarts", Operator: ">", Threshold: 0, DurationSeconds: 60, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	mine := func() (out []AlertState) {
		t.Helper()
		all, err := d.ListAlertStates(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range all {
			if s.RuleID == rule.ID {
				out = append(out, s)
			}
		}
		return out
	}

	since := time.Now().UTC().Truncate(time.Second)
	state := AlertState{RuleID: rule.ID, AppID: "api", Environment: "prod", BreachingSince: &since}
	if err := d.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	state.Firing = true
	if err := d.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	if got := mine(); len(got) != 1 || !got[0].Firing || !got[0].BreachingSince.Equal(since) {
		t.Fatalf("states %+v", got)
	}

	// Another project cannot touch the rule.
	if err := d.UpdateAlertRule(ctx, "someone-else", rule.ID, false); !errors.Is(err, ErrNotFound) {
		t.Errorf("update from another project: %v", err)
	}
	if err := d.DeleteAlertRule(ctx, "someone-else", rule.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete from another project: %v", err)
	}

	if err := d.UpdateAlertRule(ctx, project, rule.ID, false); err != nil {
		t.Fatal(err)
	}
	// A pass that began before the rule was turned off must not bring its state back.
	if err := d.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	if got := mine(); len(got) != 0 {
		t.Errorf("a rule turned off kept %+v", got)
	}
	if err := d.DeleteAlertRule(ctx, project, rule.ID); err != nil {
		t.Fatal(err)
	}
}

func TestRolloutIsRecordedOnce(t *testing.T) {
	d, ctx := throwawayDB(t), context.Background()
	ns := fmt.Sprintf("ns-%d", time.Now().UnixNano())
	for _, step := range []struct {
		revision, outcome string
		want              bool
	}{{"u/1", "ok", true}, {"u/1", "failed", false}, {"u/2", "failed", true}, {"u/2", "failed", false}} {
		if got, err := d.RecordRollout(ctx, ns, "api", step.revision, step.outcome); err != nil || got != step.want {
			t.Errorf("%+v: %v, %v", step, got, err)
		}
	}
	if all, err := d.RolloutOutcomes(ctx); err != nil || all[ns+"/api"].Revision != "u/2" || all[ns+"/api"].Outcome != "failed" || time.Since(all[ns+"/api"].DecidedAt).Abs() > time.Minute {
		t.Errorf("outcomes %v, %v", all[ns+"/api"], err)
	}
}

func TestChannelWithNoEventsGetsAll(t *testing.T) {
	d := throwawayDB(t)
	project := fmt.Sprintf("p-%d", time.Now().UnixNano())
	for name, events := range map[string][]string{"all": {}, "deploys": {"deploy.failed"}, "other": {"app.created"}} {
		if err := d.CreateNotificationChannel(&NotificationChannel{ProjectID: project, Name: name, Type: "slack", Config: []byte(`{}`), Events: events, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := d.GetChannelsForEvent(project, "deploy.failed")
	if err != nil || len(got) != 2 {
		t.Errorf("got %d channels, %v; want the unfiltered one and the subscribed one", len(got), err)
	}
}
