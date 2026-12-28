package gitpush

import (
	"context"
	"errors"
	"slices"
	"strings"
	"syscall"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/workbenchgit"
)

// failure is what a failed try means for the row.
type failure int

const (
	failSetup    failure = iota // counted: the third in a row is refused_setup
	failSetupNow                // the owner has to change something first
	failNetwork                 // origin was not reached
	failMoment                  // a race, a full disk: never the setup's fault
	failPushTime                // counted: the third in a row is refused_hook
)

const (
	maxFailures = 3
	detailLimit = 2000

	forkPushText = "git reads origin from one repository and pushes to another. Give origin one address, then press Try Again."
)

// retryWait is the wait after the attempts-th failure in a row.
func retryWait(attempts int) time.Duration {
	waits := []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute}
	return waits[min(max(attempts, 1), len(waits))-1]
}

// stepWait is the same for the folder step, which needs no network.
func stepWait(attempts int) time.Duration {
	if attempts <= 1 {
		return 30 * time.Second
	}
	return 2 * time.Minute
}

// failureOf tells trouble of the moment from a setup that needs the owner.
func failureOf(err error) failure {
	switch {
	case errors.Is(err, workbenchgit.ErrForkPushURL), errors.Is(err, workbenchgit.ErrNoDefaultBranch):
		return failSetupNow
	case isLocalTrouble(err):
		return failMoment
	}
	return failSetup
}

// isLocalTrouble reports a failure of this Mac at this moment: no room, too
// many open files, a lock another git holds. Trying again heals it, and
// nothing in the repository's setup does.
func isLocalTrouble(err error) bool {
	for _, errno := range []syscall.Errno{
		syscall.ENOSPC, syscall.EDQUOT, syscall.EMFILE, syscall.ENFILE, syscall.EAGAIN, syscall.ENOMEM, syscall.EIO,
	} {
		if errors.Is(err, errno) {
			return true
		}
	}
	text := strings.ToLower(err.Error()) // git's own words, in the C locale
	return slices.ContainsFunc([]string{
		"no space left on device", "disk quota exceeded", "disc quota exceeded", "too many open files",
		"resource temporarily unavailable", "cannot allocate memory", "input/output error", ".lock': file exists",
	}, func(words string) bool { return strings.Contains(text, words) })
}

// noOrigin: git says so on every version, in the C locale workbenchgit runs
// it with.
func noOrigin(err error) bool {
	return err != nil && strings.Contains(err.Error(), "No such remote '"+workbenchgit.Remote+"'")
}

// fetchFailed is failed for a call that needs origin.
func (s *session) fetchFailed(ctx context.Context, p db.AutomationPush, err error) error {
	if ctx.Err() == nil && workbenchgit.IsNetworkError(err) {
		return s.fail(p, failNetwork, err.Error())
	}
	return s.failed(ctx, p, err)
}

// failed records err on the row, unless the run itself was stopped: that says
// nothing about the row.
func (s *session) failed(ctx context.Context, p db.AutomationPush, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	detail := err.Error()
	if errors.Is(err, workbenchgit.ErrForkPushURL) {
		detail = forkPushText
	}
	return s.fail(p, failureOf(err), detail)
}

// fail plans the row's next try, or hands it to the owner.
func (s *session) fail(p db.AutomationPush, f failure, detail string) error {
	refused := p.State == db.PushRefusedRemote || p.State == db.PushRefusedSetup
	switch {
	case refused && !s.byPath && (f == failNetwork || f == failMoment):
		// Nothing was learned about a refusal the owner knows: it stays, silent.
		_, err := s.DB.FinishAutomationPush(p, keep(p), s.Clock.Now())
		return err
	case f == failSetupNow, f == failSetup && refused:
		return s.settle(p, db.PushRefusedSetup, detail)
	}
	state := db.PushPending
	if f == failNetwork {
		state = db.PushWaitingNetwork
	}
	attempts := 1
	if p.State == state {
		attempts = p.Attempts + 1
	}
	last := attempts >= maxFailures
	if last && f == failSetup {
		return s.settle(p, db.PushRefusedSetup, detail)
	}
	if last && f == failPushTime {
		return s.settle(p, db.PushRefusedHook, detail)
	}
	return s.finish(p, db.AutomationPushResult{
		State: state, Detail: cutDetail(detail), Attempts: attempts, NextAttemptAt: s.in(retryWait(attempts)),
	})
}

func keep(p db.AutomationPush) db.AutomationPushResult {
	return db.AutomationPushResult{State: p.State, Detail: p.Detail, Attempts: p.Attempts, NextAttemptAt: p.NextAttemptAt,
		PushedBlob: p.PushedBlob, PushedCommit: p.PushedCommit, Synced: p.Synced, KeepNotified: true}
}

// cutDetail keeps the last detailLimit characters: git says why at the end.
func cutDetail(s string) string {
	text := []rune(strings.TrimSpace(s))
	return string(text[max(0, len(text)-detailLimit):])
}
