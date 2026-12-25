package db

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestHealthAndCertificateStates(t *testing.T) {
	d, ctx := throwawayDB(t), context.Background()
	ns, at := fmt.Sprintf("ns-%d", time.Now().UnixNano()), time.Now().Truncate(time.Second)

	for _, want := range []HealthState{{ns, "api", false, &at}, {ns, "api", true, nil}} {
		if err := d.SaveHealthState(ctx, want); err != nil {
			t.Fatal(err)
		}
		all, err := d.ListHealthStates(ctx)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, got := range all {
			if got.Namespace == ns {
				n++
				if got.Reported != want.Reported || (got.Since == nil) != (want.Since == nil) || (got.Since != nil && !got.Since.Equal(at)) {
					t.Errorf("got %+v, want %+v", got, want)
				}
			}
		}
		if n != 1 {
			t.Errorf("%d rows", n)
		}
	}
	if err := d.DeleteHealthState(ctx, HealthState{Namespace: ns, AppID: "api"}); err != nil {
		t.Fatal(err)
	}

	cert := CertificateState{Namespace: ns, AppID: "api", Secret: "tls", Problem: "expiring", Since: at}
	for _, announced := range []string{"", "14d"} {
		cert.Announced = announced
		if err := d.SaveCertificateState(ctx, cert); err != nil {
			t.Fatal(err)
		}
	}
	find := func() (n int, last CertificateState) {
		all, err := d.ListCertificateStates(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range all {
			if s.Namespace == ns {
				n, last = n+1, s
			}
		}
		return
	}
	if n, got := find(); n != 1 || got.Announced != "14d" || !got.Since.Equal(at) || got.Key() != cert.Key() {
		t.Errorf("%d rows, %+v", n, got)
	}
	if err := d.DeleteCertificateState(ctx, cert); err != nil {
		t.Fatal(err)
	}
	if n, _ := find(); n != 0 {
		t.Error("not deleted")
	}
	if all, err := d.ListHealthStates(ctx); err != nil {
		t.Fatal(err)
	} else {
		for _, s := range all {
			if s.Namespace == ns {
				t.Error("health state not deleted")
			}
		}
	}
}
