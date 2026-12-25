package services

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/git"
)

const (
	annotationGitProvider   = "kubernetes.getvesta.sh/git-provider"
	annotationGitHost       = "kubernetes.getvesta.sh/git-host"
	annotationGitConnection = "kubernetes.getvesta.sh/git-connection"
	annotationGitSecret     = "kubernetes.getvesta.sh/git-secret"

	buildTimeout = 30 * time.Minute

	// jobGrace is how long a build may have no Job. The row is written before the Job is
	// created, so another API process can see one without the other.
	jobGrace = 2 * time.Minute
)

// buildWatch follows one build until it finishes.
type buildWatch struct {
	build     db.Build
	req       BuildRequest
	gitSecret string // deleted when the build ends

	// resumed marks a build picked up after a restart. It may have finished a while ago, so
	// it must not deploy over anything newer.
	resumed bool

	jobMissing int // consecutive checks that found no Job
}

// ResumeBuilds picks up the builds a previous API process was watching.
//
// Builds run as Jobs and carry on without the API, but only the API deploys the result and
// records the outcome. Without this, a build in progress during a restart -- which every
// upgrade causes -- was never deployed and stayed unfinished for good.
func (b *Builder) ResumeBuilds(ctx context.Context) {
	builds, err := b.db.OpenBuilds(ctx)
	if err != nil {
		log.Printf("[builder] could not look for unfinished builds: %v", err)
		return
	}
	// Oldest first and one at a time, so when several finished meanwhile the newest is
	// deployed last.
	for _, build := range builds {
		w := &buildWatch{build: build, resumed: true, req: BuildRequest{
			AppID: build.AppID, ProjectID: build.ProjectID, Environment: build.Environment,
			Repository: build.Repository, Branch: build.Branch, CommitSHA: build.CommitSHA,
			ImageDest: build.Image, TriggeredBy: build.TriggeredBy,
			// Matches no provider, so a Job that does not say where its commit lives
			// reports to nobody rather than to GitHub by default.
			Provider: "unknown",
		}}

		if build.JobName == "" {
			b.setBuildStatus(ctx, build.ID, "failed", "the API restarted before this build began")
			continue
		}
		job, err := b.clientset.BatchV1().Jobs(buildNamespace).Get(ctx, build.JobName, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err) && time.Since(build.CreatedAt) > buildTimeout:
			// Long over. Recorded, but not announced: nobody is waiting for this news.
			b.setBuildStatus(ctx, build.ID, "failed", "the API restarted during this build and its result was lost")
			continue
		case err == nil:
			w.gitSecret = job.Annotations[annotationGitSecret]
			w.req.ConnectionID = job.Annotations[annotationGitConnection]
			w.req.Host = job.Annotations[annotationGitHost]
			if p, ok := job.Annotations[annotationGitProvider]; ok {
				w.req.Provider = p
			}
		}

		log.Printf("[builder] resuming build %s of %s", build.ID, build.AppID)
		if b.checkBuild(ctx, w) {
			b.endWatch(ctx, w)
			continue
		}
		go b.watchBuild(w)
	}
}

// watchBuild follows a build to its end, deploying the image if it succeeds.
func (b *Builder) watchBuild(w *buildWatch) {
	ctx := context.Background()
	defer b.endWatch(ctx, w)

	every := b.pollEvery
	if every == 0 {
		every = 5 * time.Second
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()

	for {
		<-ticker.C
		if b.checkBuild(ctx, w) {
			return
		}
		if time.Since(w.build.CreatedAt) > buildTimeout {
			b.failBuild(ctx, w, git.StateError, "build timed out after 30 minutes")
			return
		}
	}
}

// endWatch drops the git token as soon as the build stops needing it, rather than leaving
// it until the Job's hour-long TTL expires.
func (b *Builder) endWatch(ctx context.Context, w *buildWatch) {
	if w.gitSecret != "" {
		b.deleteEphemeralSecret(ctx, w.gitSecret)
	}
}

// checkBuild looks at a build's Job once and acts on what it finds. It reports whether the
// build is over.
func (b *Builder) checkBuild(ctx context.Context, w *buildWatch) bool {
	job, err := b.clientset.BatchV1().Jobs(buildNamespace).Get(ctx, w.build.JobName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return b.checkMissingJob(ctx, w)
	}
	if err != nil {
		log.Printf("[builder] error checking job %s: %v", w.build.JobName, err)
		return false
	}
	w.jobMissing = 0

	for _, cond := range job.Status.Conditions {
		if cond.Status != corev1.ConditionTrue {
			continue
		}
		switch cond.Type {
		case batchv1.JobComplete:
			return b.finishSuccessfulBuild(ctx, w, cond.LastTransitionTime.Time)
		case batchv1.JobFailed:
			msg := cond.Message
			if msg == "" {
				msg = "build job failed"
			}
			b.failBuild(ctx, w, git.StateFailed, msg)
			return true
		}
	}
	return false
}

func (b *Builder) checkMissingJob(ctx context.Context, w *buildWatch) bool {
	if status, known := b.finishedAs(ctx, w); known {
		if status == "cancelled" {
			// Cancelling deletes the Job.
			b.reportStatus(ctx, w.req, git.StateCanceled, "Vesta build cancelled")
		}
		return true
	}
	// Cancelling deletes the Job a moment before it records the cancellation, so one look
	// is not enough to call it lost.
	w.jobMissing++
	if w.jobMissing < 2 || time.Since(w.build.CreatedAt) < jobGrace {
		return false
	}
	b.failBuild(ctx, w, git.StateError, "the build job was removed before it finished")
	return true
}

// finishSuccessfulBuild deploys the image, then records and announces the outcome. In that
// order, so a process that dies in between leaves a build that is resumed rather than one
// marked successful and never deployed.
func (b *Builder) finishSuccessfulBuild(ctx context.Context, w *buildWatch, finishedAt time.Time) bool {
	if _, done := b.finishedAs(ctx, w); done {
		return true // another API process got here first
	}
	if w.resumed {
		superseded, err := b.db.BuildSuperseded(ctx, w.build, finishedAt)
		if err != nil {
			log.Printf("[builder] cannot tell whether build %s is still wanted, will retry: %v", w.build.ID, err)
			return false
		}
		if superseded {
			log.Printf("[builder] build %s of %s finished while the API was down; not deploying it over something newer", w.build.ID, w.build.AppID)
			if b.setBuildStatus(ctx, w.build.ID, "success", "") {
				b.reportStatus(ctx, w.req, git.StateSuccess, "Vesta build succeeded; a newer version is deployed")
			}
			return true
		}
	}

	b.onBuildSuccess(ctx, w.req)
	if b.setBuildStatus(ctx, w.build.ID, "success", "") {
		b.notifier.Send(ctx, NotificationEvent{
			Type:        EventBuildSucceeded,
			ProjectID:   w.req.ProjectID,
			AppID:       w.req.AppID,
			Environment: w.req.Environment,
			Image:       w.req.ImageDest,
			Message:     fmt.Sprintf("Build succeeded for %s — deploying %s", w.req.AppID, w.req.ImageDest),
		})
		b.reportStatus(ctx, w.req, git.StateSuccess, "Vesta build succeeded")
	}
	return true
}

func (b *Builder) failBuild(ctx context.Context, w *buildWatch, state git.BuildState, msg string) {
	if !b.setBuildStatus(ctx, w.build.ID, "failed", msg) {
		return
	}
	b.notifier.Send(ctx, NotificationEvent{
		Type:        EventBuildFailed,
		ProjectID:   w.req.ProjectID,
		AppID:       w.req.AppID,
		Environment: w.req.Environment,
		Message:     fmt.Sprintf("Build failed for %s: %s", w.req.AppID, msg),
	})
	b.reportStatus(ctx, w.req, state, truncateForStatus(msg))
}

// finishedAs returns the recorded outcome of a build that is already over. An unreadable
// record counts as unfinished: the Job is what decides.
func (b *Builder) finishedAs(ctx context.Context, w *buildWatch) (status string, finished bool) {
	build, err := b.db.GetBuild(ctx, w.build.ID)
	if err != nil || build.Status == "pending" || build.Status == "running" {
		return "", false
	}
	return build.Status, true
}

// setBuildStatus records a build's progress and reports whether this call is the one that
// moved it. A failed write is logged and counts as having moved it, since going quiet about
// a build is worse than announcing it twice.
func (b *Builder) setBuildStatus(ctx context.Context, buildID, status, errorMsg string) bool {
	moved, err := b.db.UpdateBuildStatus(ctx, buildID, status, errorMsg)
	if err != nil {
		log.Printf("[builder] could not mark build %s as %s: %v", buildID, status, err)
		return true
	}
	return moved
}

// onBuildSuccess points the app at the new image, which the operator then rolls out.
func (b *Builder) onBuildSuccess(ctx context.Context, req BuildRequest) {
	tag := imageTag(req.ImageDest)
	if tag == "" {
		log.Printf("[builder] cannot parse image tag from %s", req.ImageDest)
		return
	}

	if err := b.RecordCommitSHA(ctx, req.AppID, req.CommitSHA); err != nil {
		log.Printf("[builder] failed to record commit SHA on VestaApp %s: %v", req.AppID, err)
	}

	if err := b.PinEnvironmentTag(ctx, req.AppID, req.Environment, tag); err != nil {
		log.Printf("[builder] failed to update VestaApp %s after build: %v", req.AppID, err)
	}
}

// imageTag returns an image reference's tag, or "" when it has none. Only a colon after the
// last slash starts a tag; an earlier one is a registry port, as in registry:5000/web:v1.
func imageTag(ref string) string {
	name := ref[strings.LastIndex(ref, "/")+1:]
	if i := strings.LastIndex(name, ":"); i >= 0 {
		return name[i+1:]
	}
	return ""
}
