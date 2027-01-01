package cmd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/gitbin"
	"watchtower/internal/logredact"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

// The limits of one read of a digest.
const (
	checkinGitTimeout = 10 * time.Second
	checkinPRTimeout  = 15 * time.Second
)

// checkinPR is what a digest takes of a branch's PR.
type checkinPR struct {
	State    string // open, merged, closed, as the reader words it
	CI       string // the summary of its checks
	Review   string // the review decision
	Comments int    // of the conversation and of the lines together
}

func (p checkinPR) line() string {
	return fmt.Sprintf("%s|%s|%s|%d", p.State, p.CI, p.Review, p.Comments)
}

// checkinPRReader reads the PR of branch from the checkout dir; nil without an
// error = the branch has none.
type checkinPRReader func(ctx context.Context, dir, branch string) (*checkinPR, error)

// readCheckinPR is the daemon's checkinPRReader, over gh.
func readCheckinPR(ctx context.Context, dir, branch string) (*checkinPR, error) {
	return readCheckinPRWith(ctx, watchmanact.GroupRun, dir, branch)
}

// readCheckinPRWith reads the PR through run. Comments on lines that could
// not be read are an error: the count is then short and would look like a
// change.
func readCheckinPRWith(ctx context.Context, run watchmanact.RunFunc, dir, branch string) (*checkinPR, error) {
	w, err := watchmanact.ReadPRWork(ctx, run, dir, branch)
	if err != nil {
		return nil, fmt.Errorf("reading the PR for the check-in digest: %w", err)
	}
	if w == nil {
		return nil, nil //nolint:nilnil // the branch has no PR
	}
	if w.LineCommentsErr != nil {
		return nil, fmt.Errorf("reading the PR's line comments for the check-in digest: %w", w.LineCommentsErr)
	}
	return &checkinPR{State: w.State, CI: checkinCIText(w.CI), Review: w.ReviewDecision, Comments: w.CommentCount}, nil
}

// checkinCIText is a PR's checks as one word of the digest.
func checkinCIText(s watchmanact.CIState) string {
	switch s {
	case watchmanact.CIGreen:
		return "green"
	case watchmanact.CIPending:
		return "pending"
	case watchmanact.CIRed:
		return "red"
	case watchmanact.CINone:
		return "none"
	}
	return fmt.Sprintf("ci-%d", int(s))
}

// checkinHead is where a session's branch stands. An empty head is a session
// without one to read: its folder is gone or is no repository, or the
// repository has no commit.
type checkinHead struct{ dir, branch, head string }

// checkinDigest is the digest of what a check-in of goal targetID would read
// at now: its data block without anything that only gets older
// (watchmangoal.CheckinDigestData), what the owner wrote in each armed session
// in it, and for each armed session its branch's
// HEAD commit, its PR line, and the hash and time of its last_reply. Two equal
// digests mean that nothing happened in between.
//
// A last reply that was not read, in time or at all, is one fixed mark
// ("unread"): it costs one turn, not one a slot, and a new reply in a session
// that is never read in time does not wake the slot.
//
// A gh that fails is no change: the last line read of that session counts,
// from watchman_goals.checkin_pr_seen, and without one it is as if there were
// no PR. After a gh that ran out of its time the other PRs are not asked for:
// one hang must not take the slot's lease. Any other failure is the error, and
// the caller then runs the turn: a missing digest never means "nothing new".
//
// It is the only writer of checkin_pr_seen (who wins a race:
// SetWatchmanCheckinPRSeen); checkin_digest is the caller's to store, under its
// claim (SetWatchmanCheckinDigest). git and gh run outside any transaction.
func checkinDigest(ctx context.Context, d *db.DB, h checkinHost, targetID int64, now time.Time) (string, error) {
	var activity watchmangoal.ActivityFunc
	if h.starts != nil {
		runs, err := h.starts(ctx)
		if err != nil {
			return "", err
		}
		activity = sessionActivity(d, log.Writer()).OfRuns(runs)
	}
	data, sessions, err := watchmangoal.CheckinDigestData(ctx, d, targetID, now, activity, h.live, h.lines)
	if err != nil {
		return "", err
	}
	var read watchmangoal.RepliesFunc
	if h.replies != nil {
		read = h.replies(d)
	}
	replies, unread, err := watchmangoal.LastReplies(ctx, read, sessions, watchmangoal.RepliesFor, h.logf)
	if err != nil {
		return "", err
	}
	last, stored, err := d.WatchmanCheckinPRSeen(ctx, targetID)
	if err != nil {
		return "", err
	}
	type sessionPart struct {
		ID    int64  `json:"id"`
		Head  string `json:"head"`
		PR    string `json:"pr"`
		Reply string `json:"reply"`
	}
	parts := make([]sessionPart, 0, len(sessions))
	seen := map[int64]string{} // of the sessions armed now only
	hung := false
	for _, id := range sessions {
		at, err := readCheckinHead(ctx, d, id)
		if err != nil {
			return "", fmt.Errorf("reading the branch of session %d: %w", id, err)
		}
		part := sessionPart{ID: id, Head: at.head, PR: last[id]}
		if r, ok := replies[id]; ok {
			sum := sha256.Sum256([]byte(r.Text))
			part.Reply = r.At.UTC().Format(time.RFC3339Nano) + "|" + hex.EncodeToString(sum[:])
		} else if slices.Contains(unread, id) {
			part.Reply = "unread"
		}
		switch {
		case at.branch == "":
			part.PR = ""
		case !hung:
			pr, timedOut, err := readCheckinPRLimited(ctx, h.pr, at)
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			switch {
			case err != nil:
				hung = timedOut
				// Ids only: gh's text may quote the repository.
				h.logf("watchman check-in: goal %d: the PR of session %d was not read, its last reading counts", targetID, id)
			case pr == nil:
				part.PR = ""
			default:
				part.PR = pr.line()
			}
		}
		if part.PR != "" {
			seen[id] = part.PR
		}
		parts = append(parts, part)
	}
	if err := d.SetWatchmanCheckinPRSeen(ctx, targetID, stored, seen); err != nil {
		return "", err
	}
	body, err := json.Marshal(struct {
		Data     json.RawMessage `json:"data"`
		Sessions []sessionPart   `json:"sessions"`
	}{data, parts})
	if err != nil {
		return "", fmt.Errorf("encoding the digest of goal %d: %w", targetID, err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}

// readCheckinPRLimited is one PR read under its limit; timedOut says it was
// the limit that ended it.
func readCheckinPRLimited(ctx context.Context, read checkinPRReader, at checkinHead) (pr *checkinPR, timedOut bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, checkinPRTimeout)
	defer cancel()
	pr, err = read(ctx, at.dir, at.branch)
	return pr, errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded), err
}

// readCheckinHead finds session id's branch and its HEAD commit: in its own
// folder, or, once its worktree is removed, that worktree's branch in the
// workbench folder it was started for.
func readCheckinHead(ctx context.Context, d *db.DB, id int64) (checkinHead, error) {
	s, err := d.GetTerminalSession(id)
	if err != nil {
		return checkinHead{}, err
	}
	there, err := isRepositoryFolder(s.FolderPath)
	if err != nil {
		return checkinHead{}, err
	}
	if there {
		branch, err := checkinGit(ctx, s.FolderPath, "symbolic-ref", "--quiet", "--short", "HEAD")
		if err != nil {
			return checkinHead{}, err
		}
		if branch == "" { // a detached HEAD
			branch = s.WorktreeBranch.String
		}
		head, err := checkinGit(ctx, s.FolderPath, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
		return checkinHead{dir: s.FolderPath, branch: branch, head: head}, err
	}
	branch := s.WorktreeBranch.String
	if branch == "" {
		return checkinHead{}, nil
	}
	folder, _, err := d.SessionFolderPath(ctx, id)
	if err != nil {
		return checkinHead{}, err
	}
	if there, err = isRepositoryFolder(folder); err != nil || !there {
		return checkinHead{}, err
	}
	head, err := checkinGit(ctx, folder, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
	return checkinHead{dir: folder, branch: branch, head: head}, err
}

// isRepositoryFolder says that folder is there and inside a git repository.
func isRepositoryFolder(folder string) (bool, error) {
	if _, err := os.Stat(folder); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		// err names the folder, which no log line may show (FILES-01).
		return false, logredact.Errorf("looking at a session's folder (%s): %s", logredact.Class(err), logredact.Text(err.Error()))
	}
	return gitbin.InsideRepository(folder), nil
}

// checkinGit is one git read under its limit, in its own process group. ""
// is git's quiet "no such ref" (exit 1). Git's stderr may name a folder or a
// branch: a log line shows only its fingerprint (FILES-01).
func checkinGit(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(gitbin.WithProcessGroup(ctx), checkinGitTimeout)
	defer cancel()
	out, err := watchmanact.GitRead(ctx, dir, "git", args...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}
	if err != nil {
		cause := logredact.Class(err)
		if exit != nil {
			cause = exit.String()
		}
		return "", logredact.Errorf("git %s (%s): %s", args[0], cause, logredact.Text(logredact.Full(err)))
	}
	return strings.TrimSpace(string(out)), nil
}
