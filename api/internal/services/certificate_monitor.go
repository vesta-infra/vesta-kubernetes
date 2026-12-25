package services

import (
	"context"
	"fmt"
	"log"
	"math"
	"strings"
	"time"

	"kubernetes.getvesta.sh/api/internal/db"
)

// Certificate states, from the visitor's point of view: does https work, and if not, is
// it being dealt with.
const (
	CertIssued    = "issued"
	CertExpiring  = "expiring" // still valid, but should have been renewed by now
	CertPending   = "pending"  // on its way
	CertFailed    = "failed"   // will not arrive without someone acting
	CertExpired   = "expired"
	CertUnmanaged = "unmanaged" // the ingress controller or the user's annotations decide
)

// CertificateStatus is one TLS certificate of an app in one environment. An empty Secret
// means the ingress could not be read, so nothing is known about that environment.
type CertificateStatus struct {
	Project, App, Environment string
	Secret                    string
	Hosts                     []string
	State, Message            string
	ExpiresAt                 time.Time
}

const (
	certificateInterval = 10 * time.Minute

	problemExpiring = "expiring"
	problemUnissued = "unissued"

	// Renewal takes a few minutes when all is well, and so does issuing.
	expiringAfter = time.Hour
	failedAfter   = 15 * time.Minute
	pendingAfter  = time.Hour
)

type certificateStore interface {
	ListCertificateStates(ctx context.Context) ([]db.CertificateState, error)
	SaveCertificateState(ctx context.Context, s db.CertificateState) error
	DeleteCertificateState(ctx context.Context, s db.CertificateState) error
}

// CertificateMonitor announces certificates that are running out, or that never arrive.
type CertificateMonitor struct {
	store  certificateStore
	notify eventSender
	list   func(ctx context.Context) ([]CertificateStatus, error)
	lock   func(ctx context.Context) (bool, func(), error)
	now    func() time.Time
}

func NewCertificateMonitor(database *db.DB, notifier *Notifier, list func(ctx context.Context) ([]CertificateStatus, error)) *CertificateMonitor {
	return &CertificateMonitor{store: database, notify: notifier, list: list, now: time.Now,
		lock: func(ctx context.Context) (bool, func(), error) {
			return database.TryAdvisoryLock(ctx, db.AdvisoryLockCertificateMonitor)
		},
	}
}

func (m *CertificateMonitor) Start(ctx context.Context) {
	ticker := time.NewTicker(certificateInterval)
	defer ticker.Stop()
	for {
		pass, cancel := context.WithTimeout(ctx, certificateInterval)
		if err := m.check(pass); err != nil && ctx.Err() == nil {
			log.Printf("[monitor] checking certificates: %v", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *CertificateMonitor) check(ctx context.Context) error {
	locked, release, err := m.lock(ctx)
	if err != nil || !locked {
		return err
	}
	defer release()

	certs, err := m.list(ctx)
	if err != nil {
		return err
	}
	saved, err := m.store.ListCertificateStates(ctx)
	if err != nil {
		return err
	}
	states := map[string]db.CertificateState{}
	for _, s := range saved {
		states[s.Key()] = s
	}

	unknown := map[string]bool{}
	for _, c := range certs {
		namespace := c.Project + "-" + c.Environment
		if c.Secret == "" {
			unknown[namespace+"/"+c.App] = true
			continue
		}
		id := db.CertificateState{Namespace: namespace, AppID: c.App, Secret: c.Secret}
		prev, had := states[id.Key()]
		if !had {
			prev = id
		}
		delete(states, id.Key())

		next, event := stepCertificate(prev, c, m.now())
		switch {
		case next.Problem == "":
			if had {
				err = m.store.DeleteCertificateState(ctx, next)
			}
		case !had || next.Problem != prev.Problem || next.Announced != prev.Announced:
			err = m.store.SaveCertificateState(ctx, next)
		}
		if err != nil {
			return err
		}
		if event != "" {
			m.notify.Send(ctx, NotificationEvent{Type: event, ProjectID: c.Project, AppID: c.App, Environment: c.Environment,
				Message: certificateMessage(event, c, m.now()), Extra: certificateExtra(c)})
		}
	}

	// What is left belongs to certificates that are no longer wanted.
	for _, s := range states {
		if unknown[s.Namespace+"/"+s.AppID] {
			continue
		}
		if err := m.store.DeleteCertificateState(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

// expiryStages are the days left at which a certificate running out is announced, each
// more pressing than the one before.
var expiryStages = []struct {
	name string
	days float64
}{{"14d", 14}, {"7d", 7}, {"3d", 3}, {"1d", 1}, {"expired", 0}}

func stageRank(name string) int {
	for i, s := range expiryStages {
		if s.name == name {
			return i + 1
		}
	}
	return 0
}

func expiryStage(left time.Duration) string {
	stage := expiryStages[0].name
	for _, s := range expiryStages {
		if left <= time.Duration(s.days*24)*time.Hour {
			stage = s.name
		}
	}
	return stage
}

// stepCertificate moves one certificate's state forward and returns the event to announce,
// if any. A state without a Problem is one to forget.
func stepCertificate(prev db.CertificateState, c CertificateStatus, now time.Time) (db.CertificateState, EventType) {
	next := prev
	problem, stage, event, wait := "", "", EventType(""), time.Duration(0)
	switch c.State {
	case CertExpiring:
		problem, stage, event, wait = problemExpiring, expiryStage(c.ExpiresAt.Sub(now)), EventCertificateExpiring, expiringAfter
	case CertExpired:
		problem, stage, event = problemExpiring, "expired", EventCertificateExpiring
	case CertFailed:
		problem, stage, event, wait = problemUnissued, problemUnissued, EventCertificateFailed, failedAfter
	case CertPending:
		problem, stage, event, wait = problemUnissued, problemUnissued, EventCertificateFailed, pendingAfter
	default:
		next.Problem, next.Announced = "", ""
		if prev.Announced != "" && c.State == CertIssued {
			return next, EventCertificateRecovered
		}
		return next, ""
	}

	if prev.Problem != problem {
		next.Problem, next.Since = problem, now
	}
	said := prev.Announced == stage || (problem == problemExpiring && stageRank(prev.Announced) >= stageRank(stage))
	if said || now.Sub(next.Since) < wait {
		return next, ""
	}
	next.Announced = stage
	return next, event
}

func certificateMessage(event EventType, c CertificateStatus, now time.Time) string {
	name := fmt.Sprintf("%s (%s in %s)", strings.Join(c.Hosts, ", "), c.App, c.Environment)
	date := c.ExpiresAt.UTC().Format("2 January 2006")
	switch {
	case event == EventCertificateRecovered:
		return fmt.Sprintf("The certificate for %s is in order again. It is valid until %s.", name, date)
	case event == EventCertificateFailed:
		return fmt.Sprintf("There is a problem with the certificate for %s. %s", name, c.Message)
	case c.State == CertExpired:
		return strings.TrimSpace(fmt.Sprintf("The certificate for %s expired on %s. %s", name, date,
			strings.TrimSpace(strings.TrimPrefix(c.Message, "The certificate has expired."))))
	}
	left := "less than a day"
	if days := int(math.Floor(c.ExpiresAt.Sub(now).Hours() / 24)); days == 1 {
		left = "1 day"
	} else if days > 1 {
		left = fmt.Sprintf("%d days", days)
	}
	return fmt.Sprintf("The certificate for %s expires in %s, on %s. %s", name, left, date, c.Message)
}

func certificateExtra(c CertificateStatus) map[string]interface{} {
	extra := map[string]interface{}{"hosts": c.Hosts, "state": c.State}
	if !c.ExpiresAt.IsZero() {
		extra["expiresAt"] = c.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return extra
}
