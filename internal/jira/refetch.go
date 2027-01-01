package jira

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
)

// refetchPagesPerPass bounds the one-time field refetch: at most this many
// search pages (refetchPageSize issues each) per account per sync pass,
// shared across its projects, so a big site spreads the walk over passes
// instead of holding up the normal sync.
const refetchPagesPerPass = 20

// refetchPageSize is the refetch's search page size.
const refetchPageSize = 100

// refetchFields runs the one-time field refetch (migration 00214,
// docs/features/jira-custom-fields.md): rows stored before the sync kept every
// custom field hold only the board-mapped roles, so each pending project of a
// selected board is walked `project = X AND id > <cursor> ORDER BY id ASC`,
// and its stored issues get custom_fields_json and raw_json rewritten. Nothing
// else is written: no insert, no watermark, no updated_at, so no automation
// event and no backfill. The cursor is stored after every page and an empty
// page finishes the project.
//
// A failed page leaves the cursor where it was. A failure the project itself
// causes (refetchGiveUp: a 4xx other than 408 and 429, a response that does not
// decode, a bad issue id, a page that does not move the cursor) would repeat
// on every pass, so it is logged and the project's refetch is given up: its
// issues keep their old keys until they change in Jira. Anything else — a
// 408/429/5xx after the client's own retries, a network failure, a cancelled
// context, a database write — stops the pass and is returned for the caller
// to log, or to abort the account on when it is accountLost; the next pass
// resumes from the cursor.
func (s *Syncer) refetchFields(ctx context.Context) error {
	pending, err := s.db.JiraFieldRefetchPending(s.accountID)
	if err != nil {
		return err
	}
	if len(pending) == 0 {
		return nil
	}
	if err := s.loadFieldNames(); err != nil {
		return err
	}
	budget := refetchPagesPerPass
	for _, p := range pending {
		if budget == 0 {
			return nil
		}
		if !validProjectKeyRe.MatchString(p.ProjectKey) {
			continue
		}
		mapped, err := s.projectMappedFieldIDs(p.ProjectKey)
		if err != nil {
			return err
		}
		used, err := s.refetchProject(ctx, p, mapped, budget)
		budget -= used
		if err == nil {
			continue
		}
		var giveUp *refetchGiveUp
		if !errors.As(err, &giveUp) || accountLost(err) {
			return fmt.Errorf("refetching fields of project %s: %w", p.ProjectKey, err)
		}
		s.logger.Printf("field refetch: giving up on project %s (its issues keep their stored fields): %s",
			p.ProjectKey, refetchLogText(err))
		if err := s.db.FinishJiraFieldRefetch(s.accountID, p.ProjectKey); err != nil {
			return &refetchWriteError{err}
		}
	}
	return nil
}

// refetchGiveUp marks a refetch failure the project itself causes, which a
// later pass would hit again: refetchFields stops walking that project.
// local is true for an error the refetch built itself from ids alone, whose
// text a log line may carry whole.
type refetchGiveUp struct {
	err   error
	local bool
}

func (e *refetchGiveUp) Error() string { return e.err.Error() }
func (e *refetchGiveUp) Unwrap() error { return e.err }

// refetchWriteError marks a failed database write of the refetch: it stops
// the pass, cursor and pending kept.
type refetchWriteError struct{ err error }

func (e *refetchWriteError) Error() string { return e.err.Error() }
func (e *refetchWriteError) Unwrap() error { return e.err }

// searchFailureIsPermanent reports whether a failed refetch search would fail
// the same way on the next pass: Jira refused the request (a 4xx other than
// 408 and 429, a 401 that is neither a lost account nor an API token replaced
// mid-request included) or answered 200 with a body that does not decode.
// Anything else — a 408/429/5xx, a response cut off, no response — may pass
// later.
func searchFailureIsPermanent(err error) bool {
	if accountLost(err) || errors.Is(err, errAPITokenChanged) {
		return false
	}
	var rs *responseStatusError
	if errors.As(err, &rs) {
		return rs.status == http.StatusOK || refusedForGood(rs.status)
	}
	var hs *HTTPStatusError
	if errors.As(err, &hs) {
		return refusedForGood(hs.Status)
	}
	return false
}

// refusedForGood is a 4xx status other than 408 and 429.
func refusedForGood(status int) bool {
	return status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests
}

// refetchLogText is err for a refetch log line (FILES-01). An error may carry
// a response or token-endpoint body anywhere in its text, so only its class
// (status, account lost, cancelled, database write, …) is spelled out and the
// whole text shows as a fingerprint — except a give-up the refetch built
// from ids alone, logged whole. logredact.Full(err) keeps the text for the
// places that store it.
func refetchLogText(err error) string {
	var gu *refetchGiveUp
	if errors.As(err, &gu) && gu.local {
		return err.Error()
	}
	class := "request failed"
	var rs *responseStatusError
	var hs *HTTPStatusError
	var we *refetchWriteError
	switch {
	case accountLost(err):
		class = "account lost"
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		class = "cancelled"
	case errors.As(err, &we):
		class = "database write failed"
	case errors.Is(err, errAPITokenChanged):
		class = "API token changed mid-request"
	case errors.As(err, &rs) && rs.status == http.StatusOK:
		class = "undecodable response"
	case errors.As(err, &rs):
		class = fmt.Sprintf("status %d", rs.status)
	case errors.As(err, &hs):
		class = fmt.Sprintf("status %d", hs.Status)
	}
	return class + " [" + logredact.Body([]byte(err.Error())) + "]"
}

// refetchProject walks one project from p.AfterID for at most budget pages
// and returns how many it requested.
func (s *Syncer) refetchProject(ctx context.Context, p db.JiraFieldRefetch, mapped []string, budget int) (int, error) {
	after := p.AfterID
	used := 0
	for used < budget {
		jql := fmt.Sprintf("project = %s AND id > %d ORDER BY id ASC", p.ProjectKey, after)
		used++
		result, err := s.client.searchIssues(ctx, jql, refetchPageSize, "", mapped...)
		if err != nil {
			err = fmt.Errorf("searching issues after id %d: %w", after, err)
			if searchFailureIsPermanent(err) {
				return used, &refetchGiveUp{err: err}
			}
			return used, err
		}
		if result.Issues == nil {
			// A 200 without an issues list is malformed, not the end: it would
			// answer the same way next pass, so give the project up.
			return used, &refetchGiveUp{err: fmt.Errorf("page after id %d has no issues list", after), local: true}
		}
		if len(result.Issues) == 0 {
			if err := s.db.FinishJiraFieldRefetch(s.accountID, p.ProjectKey); err != nil {
				return used, &refetchWriteError{err}
			}
			return used, nil
		}
		rows := make([]db.JiraIssueFieldsUpdate, 0, len(result.Issues))
		last := after
		for _, issue := range result.Issues {
			id, err := strconv.ParseInt(issue.ID, 10, 64)
			if err != nil {
				return used, &refetchGiveUp{err: fmt.Errorf("issue %s has a non-numeric id", issue.Key), local: true}
			}
			last = max(last, id)
			raw, err := json.Marshal(issue)
			if err != nil {
				return used, &refetchGiveUp{err: fmt.Errorf("encoding issue %s: %w", issue.Key, err), local: true}
			}
			rows = append(rows, db.JiraIssueFieldsUpdate{
				Key:              issue.Key,
				CustomFieldsJSON: s.customFieldsJSON(issue, result.Names),
				RawJSON:          string(raw),
			})
		}
		if last <= after {
			// The search ignored the cursor: asking again would loop.
			return used, &refetchGiveUp{err: fmt.Errorf("page after id %d did not move past it", after), local: true}
		}
		if _, err := s.db.UpdateJiraIssueCustomFields(s.accountID, rows); err != nil {
			return used, &refetchWriteError{err}
		}
		if err := s.db.SetJiraFieldRefetchCursor(s.accountID, p.ProjectKey, last); err != nil {
			return used, &refetchWriteError{err}
		}
		after = last
	}
	return used, nil
}

// projectMappedFieldIDs lists the custom field ids the account's selected
// boards of projectKey map to a role: *navigable may leave one out, so the
// refetch asks for them by name, as the normal pass does.
func (s *Syncer) projectMappedFieldIDs(projectKey string) ([]string, error) {
	boards, err := s.db.GetJiraSelectedBoards(s.accountID)
	if err != nil {
		return nil, fmt.Errorf("getting selected boards: %w", err)
	}
	seen := map[string]bool{}
	var ids []string
	for _, b := range boards {
		if b.ProjectKey != projectKey {
			continue
		}
		fieldMap, err := s.db.GetJiraBoardFieldMap(s.accountID, b.ID)
		if err != nil {
			return nil, fmt.Errorf("loading field map for board %d: %w", b.ID, err)
		}
		for _, fm := range fieldMap {
			if !seen[fm.FieldID] {
				seen[fm.FieldID] = true
				ids = append(ids, fm.FieldID)
			}
		}
	}
	return ids, nil
}
