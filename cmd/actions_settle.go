package cmd

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"watchtower/internal/automations"
	"watchtower/internal/db"
)

var (
	actionsSettleFlagAutomation  int64
	actionsSettleFlagContentHash string
)

var actionsSettleDraftCmd = &cobra.Command{
	Use:   "settle-draft <id>",
	Short: "Mark a save_automation proposal done after the owner saved its recipe from the draft",
	Long: `A save_automation proposal's Open Draft opens its recipe in the automation
editor; the owner may edit it there and save it with the editor's own save
(automations save). This then marks the proposal applied, with a result
saying it was saved from the draft — so it leaves the Inbox and the next
assistant turn learns the outcome. --automation names the automation the
save wrote; it must be the file the proposal saves. --content-hash is the
content hash of the bytes that save wrote: the automation must still be
indexed at exactly those bytes, so a later save or rescan is never credited.

Only a pending row is settled. A row decided meanwhile (approved, rejected,
applied, failed — on any surface) is left as it is: the first decision wins,
and the command still exits 0, printing {"settled":false,"status":…,
"reason":…}. The same no-op (with its reason) when the automation is no
longer at the saved bytes.
An owner gesture (AGENT-07): refused under an AI agent, otherwise run only on
the owner's Confirm in the Desktop (granted without a window for the
Desktop's own launch).`,
	Args: cobra.ExactArgs(1),
	RunE: runActionsSettleDraft,
}

func init() {
	actionsSettleDraftCmd.Flags().BoolVar(&actionsFlagJSON, "json", false, "output JSON (the Desktop contract)")
	actionsSettleDraftCmd.Flags().Int64Var(&actionsSettleFlagAutomation, "automation", 0,
		"the automation the draft's save wrote")
	actionsSettleDraftCmd.Flags().StringVar(&actionsSettleFlagContentHash, "content-hash", "",
		"the content hash of the bytes the draft's save wrote")
	actionsCmd.AddCommand(actionsSettleDraftCmd)
}

// settleDraftResult is the settled row's result_json.
type settleDraftResult struct {
	AutomationID   int64  `json:"automation_id"`
	Path           string `json:"path"`
	ApprovalHash   string `json:"approval_hash"`
	SavedFromDraft bool   `json:"saved_from_draft"`
	// ContentHash is the saved bytes' content hash.
	ContentHash string `json:"content_hash"`
	// Edited is whether the saved bytes differ from the proposal's recipe
	// text (any edit, a name or description too). An edited settlement is
	// never read as the assistant's save (db.LatestAppliedAutomationSave).
	Edited bool   `json:"edited"`
	Note   string `json:"note"`
}

// settleDraftJSON is `settle-draft --json`'s output.
type settleDraftJSON struct {
	Settled bool   `json:"settled"`
	Status  string `json:"status"`
	// Reason says why a no-op settled nothing; "" when settled.
	Reason string     `json:"reason"`
	Action actionJSON `json:"action"`
}

const (
	settledFromDraftNote       = "The owner saved this recipe from the draft in the automation editor."
	settledFromDraftEditedNote = "The owner saved this recipe from the draft in the automation editor, with their own edits."
)

func runActionsSettleDraft(cmd *cobra.Command, args []string) error {
	const verb = "settle a proposal saved from its draft"
	if err := refuseUnderAgent(verb); err != nil {
		return err
	}
	// The arguments are checked before the owner is asked: a call that
	// cannot run never opens a confirmation.
	id, err := parseActionID(args[0])
	if err != nil {
		return err
	}
	if actionsSettleFlagAutomation <= 0 {
		return errors.New("--automation is required: the automation the draft's save wrote")
	}
	if actionsSettleFlagContentHash == "" {
		return errors.New("--content-hash is required: the content hash of the bytes the draft's save wrote")
	}
	if err := confirmWithOwner(verb, actionConfirmDetail(args[0])); err != nil {
		return err
	}
	_, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	if err := database.SetBusyTimeout(ownerWriteBusyTimeout); err != nil {
		return err
	}
	row, err := database.GetAgentAction(id)
	if err != nil {
		return fmt.Errorf("reading action #%d: %w", id, err)
	}
	if row == nil {
		return fmt.Errorf("no action #%d", id)
	}
	if row.Tool != "save_automation" {
		return fmt.Errorf("action #%d is a %s, not a save_automation proposal", id, row.Tool)
	}
	out := settleDraftJSON{}
	// Decided already: reported as it is, before the saved automation is
	// read (it may be gone by now). The UPDATE below still guards a race.
	if row.Status != "pending" {
		out.Reason = "it was already " + row.Status
	} else {
		result, path, reason, err := settleDraftResultFor(database, row, actionsSettleFlagAutomation,
			actionsSettleFlagContentHash)
		switch {
		case err != nil:
			return err
		case reason != "":
			out.Reason = reason
		default:
			// The checks above are repeated inside the UPDATE: a decision, a
			// save or a removal landing in between is never credited.
			if out.Settled, err = database.SettleSaveAutomationFromDraft(id, actionsSettleFlagAutomation, path,
				actionsSettleFlagContentHash, result); err != nil {
				return err
			}
		}
	}
	if row, err = database.GetAgentAction(id); err != nil {
		return fmt.Errorf("reading action #%d: %w", id, err)
	}
	if row == nil {
		return fmt.Errorf("no action #%d", id)
	}
	if !out.Settled && out.Reason == "" {
		out.Reason = settleNoOpReason(row.Status)
	}
	out.Status, out.Action = row.Status, toActionJSON(*row)
	w := cmd.OutOrStdout()
	if actionsFlagJSON {
		return writeJSON(w, out)
	}
	if out.Settled {
		fmt.Fprintf(w, "Action #%d settled: saved from the draft.\n", id)
	} else {
		fmt.Fprintf(w, "Action #%d left as it is: %s.\n", id, out.Reason)
	}
	return nil
}

// Why a pending proposal is left as it is.
const (
	settleRevisionChanged = "the automation's file changed again after the save"
	// settleLostRace: the UPDATE found the revision gone after the checks
	// passed — removed or changed, it cannot tell which.
	settleLostRace = "the automation was removed or its file changed again after the save"
	settleRemoved  = "the automation was removed"
)

// settleNoOpReason is why the conditional UPDATE settled nothing, read from
// the row's status after it: decided meanwhile, or — still pending — the
// saved revision went away between the checks and the write.
func settleNoOpReason(status string) string {
	if status == "pending" {
		return settleLostRace
	}
	return "it was already " + status
}

// settleDraftResultFor is the result_json of row settled by automation
// automationID's save of the bytes hashing contentHash, and the proposal's
// path. An error when that automation is not the file the proposal saves; a
// reason (nothing settled) when it was removed or is no longer indexed at
// those bytes — a later save or rescan is never credited to the draft.
func settleDraftResultFor(database *db.DB, row *db.AgentAction, automationID int64, contentHash string) (result, path, reason string, err error) {
	var pinned struct {
		Path       string `json:"path"`
		RecipeText string `json:"recipe_text"`
	}
	if err := json.Unmarshal([]byte(row.ArgsJSON), &pinned); err != nil {
		return "", "", "", fmt.Errorf("action #%d: stored args: %w", row.ID, err)
	}
	a, err := database.GetAutomation(automationID)
	if err != nil {
		return "", "", "", err
	}
	if pinned.Path == "" || a.Path != pinned.Path {
		return "", "", "", fmt.Errorf("automation #%d is not the recipe action #%d saves (%s)", automationID, row.ID, pinned.Path)
	}
	if a.RemovedAt != nil {
		return "", "", settleRemoved, nil
	}
	if a.ContentHash != contentHash {
		return "", "", settleRevisionChanged, nil
	}
	out := settleDraftResult{
		AutomationID: a.ID, Path: a.Path, ApprovalHash: a.ApprovalHash, ContentHash: a.ContentHash,
		SavedFromDraft: true, Edited: automations.ContentHash([]byte(pinned.RecipeText)) != contentHash,
		Note: settledFromDraftNote,
	}
	if out.Edited {
		out.Note = settledFromDraftEditedNote
	}
	data, err := json.Marshal(out)
	if err != nil {
		return "", "", "", err
	}
	return string(data), a.Path, "", nil
}
