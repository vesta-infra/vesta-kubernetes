package services

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"kubernetes.getvesta.sh/api/internal/db"
)

type memCertificateStore map[string]db.CertificateState

func (m memCertificateStore) ListCertificateStates(context.Context) ([]db.CertificateState, error) {
	var out []db.CertificateState
	for _, s := range m {
		out = append(out, s)
	}
	return out, nil
}
func (m memCertificateStore) SaveCertificateState(_ context.Context, s db.CertificateState) error {
	m[s.Key()] = s
	return nil
}
func (m memCertificateStore) DeleteCertificateState(_ context.Context, s db.CertificateState) error {
	delete(m, s.Key())
	return nil
}

func TestCertificateAnnouncements(t *testing.T) {
	const day = 24 * time.Hour
	ctx, now := context.Background(), t0
	var sent sentEvents
	var certs []CertificateStatus
	var listErr error
	store := memCertificateStore{}
	m := &CertificateMonitor{store: store, notify: &sent, now: func() time.Time { return now },
		list: func(context.Context) ([]CertificateStatus, error) { return certs, listErr },
		lock: func(context.Context) (bool, func(), error) { return true, func() {}, nil }}
	expires := t0.Add(20 * day)
	run := func(d time.Duration, want ...string) {
		t.Helper()
		for end := now.Add(d); now.Before(end); now = now.Add(certificateInterval) {
			// What the lister would say as time passes.
			for i := range certs {
				if certs[i].State == CertExpiring && !now.Before(expires) {
					certs[i].State, certs[i].Message = CertExpired, "The certificate has expired. Renewal failed."
				}
			}
			if err := m.check(ctx); err != nil && listErr == nil {
				t.Fatal(err)
			}
		}
		var got []string
		for _, e := range sent {
			got = append(got, e.Message)
		}
		if len(got) != len(want) {
			t.Fatalf("sent %q, want %q", got, want)
		}
		for i := range want {
			if !strings.Contains(got[i], want[i]) {
				t.Errorf("sent %q, want %q", got[i], want[i])
			}
		}
		sent = nil
	}
	set := func(state, message string) {
		certs = []CertificateStatus{{Project: "shop", App: "api", Environment: "prod", Secret: "tls", Hosts: []string{"a.test"}, State: state, Message: message, ExpiresAt: expires}}
	}

	set(CertPending, "Requested.")
	run(50 * time.Minute)
	set(CertIssued, "") // the usual case: nobody hears of it
	run(6*day - 50*time.Minute)

	set(CertExpiring, "Replace it before it expires.")
	run(day, "a.test (api in prod) expires in 13 days, on 21 January 2026. Replace it")
	certs = []CertificateStatus{{Project: "shop", App: "api", Environment: "prod"}} // unreadable for a while
	run(day)
	set(CertExpiring, "Replace it before it expires.")
	run(4 * day)
	listErr = errors.New("API down")
	run(time.Hour)
	listErr = nil
	run(11*day, "expires in 7 days", "expires in 3 days", "expires in 1 day,", "expired on 21 January 2026. Renewal failed.")
	expires = now.Add(90 * day)
	set(CertIssued, "")
	run(day, "in order again. It is valid until")

	set(CertFailed, "The order is invalid.")
	run(10 * time.Minute)
	run(day, "problem with the certificate for a.test (api in prod). The order is invalid.")
	certs = nil // the domain was removed
	run(time.Hour)
	if len(store) != 0 {
		t.Errorf("left %v", store)
	}

	set(CertPending, "Waiting for the domain check: no such host")
	run(day, "no such host")
}
