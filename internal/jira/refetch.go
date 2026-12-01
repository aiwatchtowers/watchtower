package jira

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"watchtower/internal/db"
)

// refetchPagesPerPass bounds the one-time field refetch: at most this many
// search pages (refetchPageSize issues each) per account per sync pass,
// shared across its projects, so a big site spreads the walk over passes
// instead of holding up the normal sync.
const refetchPagesPerPass = 20

// refetchPageSize is the refetch's search page size.
const refetchPageSize = 100

// refetchFields runs the one-time field refetch (migration 00213,
// docs/features/jira-custom-fields.md): rows stored before the sync kept every
// custom field hold only the board-mapped roles, so each pending project of a
// selected board is walked `project = X AND id > <cursor> ORDER BY id ASC`,
// and its stored issues get custom_fields_json and raw_json rewritten. Nothing
// else is written: no insert, no watermark, no updated_at, so no automation
// event and no backfill. The cursor is stored after every page and an empty
// page finishes the project. A failed page leaves the cursor where it was: a
// 429/5xx (after the client's own retries), a network failure or a cancelled
// context stops the pass, and the error is returned for the caller to log —
// or to abort the account on, when it is accountLost; any other failure (a
// 4xx, a bad id, a write error) is logged and the next project runs.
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
		err = fmt.Errorf("refetching fields of project %s: %w", p.ProjectKey, err)
		if refetchStopsPass(ctx, err) {
			return err
		}
		// A project that keeps failing the same way (a 400/403, a bad id, a
		// write it cannot make) must not hold up the projects after it on
		// every pass: it stays pending with its cursor, the next one runs.
		s.logger.Printf("field refetch: skipping project %s this pass: %v", p.ProjectKey, err)
	}
	return nil
}

// refetchStopsPass reports whether a project's refetch error ends the whole
// pass rather than only that project's turn: a lost account (the caller
// aborts the sync), a cancelled pass, a rate limit, a 5xx or a request that
// got no answer — all of which the next project would hit too.
func refetchStopsPass(ctx context.Context, err error) bool {
	if accountLost(err) || ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var rs *responseStatusError
	if errors.As(err, &rs) {
		return rs.status >= 500
	}
	var hs *HTTPStatusError
	if errors.As(err, &hs) { // the client's rate-limit retries ran out
		return hs.Status == http.StatusTooManyRequests || hs.Status >= 500
	}
	var fe *refetchFetchError
	return errors.As(err, &fe) // no response at all (network)
}

// refetchFetchError marks an error of the refetch's search request, as
// opposed to one of handling its page.
type refetchFetchError struct{ err error }

func (e *refetchFetchError) Error() string { return e.err.Error() }
func (e *refetchFetchError) Unwrap() error { return e.err }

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
			return used, &refetchFetchError{fmt.Errorf("searching issues after id %d: %w", after, err)}
		}
		if len(result.Issues) == 0 {
			return used, s.db.FinishJiraFieldRefetch(s.accountID, p.ProjectKey)
		}
		rows := make([]db.JiraIssueFieldsUpdate, 0, len(result.Issues))
		last := after
		for _, issue := range result.Issues {
			id, err := strconv.ParseInt(issue.ID, 10, 64)
			if err != nil {
				return used, fmt.Errorf("issue %s has a non-numeric id %q", issue.Key, issue.ID)
			}
			last = max(last, id)
			raw, err := json.Marshal(issue)
			if err != nil {
				return used, fmt.Errorf("encoding issue %s: %w", issue.Key, err)
			}
			rows = append(rows, db.JiraIssueFieldsUpdate{
				Key:              issue.Key,
				CustomFieldsJSON: s.customFieldsJSON(issue, result.Names),
				RawJSON:          string(raw),
			})
		}
		if last <= after {
			// The search ignored the cursor: asking again would loop.
			return used, fmt.Errorf("page after id %d did not move past it", after)
		}
		if _, err := s.db.UpdateJiraIssueCustomFields(s.accountID, rows); err != nil {
			return used, err
		}
		if err := s.db.SetJiraFieldRefetchCursor(s.accountID, p.ProjectKey, last); err != nil {
			return used, err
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
