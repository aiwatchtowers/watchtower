package cmd

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"watchtower/internal/db"
)

var actionsSettleFlagAutomation int64

var actionsSettleDraftCmd = &cobra.Command{
	Use:   "settle-draft <id>",
	Short: "Mark a save_automation proposal done after the owner saved its recipe from the draft",
	Long: `A save_automation proposal's Open Draft opens its recipe in the automation
editor; the owner may edit it there and save it with the editor's own save
(automations save). This then marks the proposal applied, with a result
saying it was saved from the draft — so it leaves the Inbox and the next
assistant turn learns the outcome. --automation names the automation the
save wrote; it must be the file the proposal saves.

Only a pending row is settled. A row decided meanwhile (approved, rejected,
applied, failed — on any surface) is left as it is: the first decision wins,
and the command still exits 0, printing {"settled":false,"status":…}.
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
	actionsCmd.AddCommand(actionsSettleDraftCmd)
}

// settleDraftResult is the settled row's result_json.
type settleDraftResult struct {
	AutomationID   int64  `json:"automation_id"`
	Path           string `json:"path"`
	ApprovalHash   string `json:"approval_hash"`
	SavedFromDraft bool   `json:"saved_from_draft"`
	// Edited is whether the saved recipe differs from the proposal's (its
	// approval hash is not the pinned one).
	Edited bool   `json:"edited"`
	Note   string `json:"note"`
}

// settleDraftJSON is `settle-draft --json`'s output.
type settleDraftJSON struct {
	Settled bool       `json:"settled"`
	Status  string     `json:"status"`
	Action  actionJSON `json:"action"`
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
	if err := confirmWithOwner(verb, actionConfirmDetail(args[0])); err != nil {
		return err
	}
	id, err := parseActionID(args[0])
	if err != nil {
		return err
	}
	if actionsSettleFlagAutomation <= 0 {
		return errors.New("--automation is required: the automation the draft's save wrote")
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
	result, err := settleDraftResultFor(database, row, actionsSettleFlagAutomation)
	if err != nil {
		return err
	}
	settled, err := database.SettleSaveAutomationFromDraft(id, result)
	if err != nil {
		return err
	}
	if row, err = database.GetAgentAction(id); err != nil {
		return fmt.Errorf("reading action #%d: %w", id, err)
	}
	if row == nil {
		return fmt.Errorf("no action #%d", id)
	}
	w := cmd.OutOrStdout()
	if actionsFlagJSON {
		return writeJSON(w, settleDraftJSON{Settled: settled, Status: row.Status, Action: toActionJSON(*row)})
	}
	if settled {
		fmt.Fprintf(w, "Action #%d settled: saved from the draft.\n", id)
	} else {
		fmt.Fprintf(w, "Action #%d was already %s; left as it is.\n", id, row.Status)
	}
	return nil
}

// settleDraftResultFor is the result_json of row settled by automation
// automationID's save, refused when that automation is not the file the
// proposal saves.
func settleDraftResultFor(database *db.DB, row *db.AgentAction, automationID int64) (string, error) {
	var pinned struct {
		Path         string `json:"path"`
		ApprovalHash string `json:"approval_hash"`
	}
	if err := json.Unmarshal([]byte(row.ArgsJSON), &pinned); err != nil {
		return "", fmt.Errorf("action #%d: stored args: %w", row.ID, err)
	}
	a, err := database.GetAutomation(automationID)
	if err != nil {
		return "", err
	}
	if pinned.Path == "" || a.Path != pinned.Path {
		return "", fmt.Errorf("automation #%d is not the recipe action #%d saves (%s)", automationID, row.ID, pinned.Path)
	}
	out := settleDraftResult{
		AutomationID: a.ID, Path: a.Path, ApprovalHash: a.ApprovalHash, SavedFromDraft: true,
		Edited: a.ApprovalHash != pinned.ApprovalHash, Note: settledFromDraftNote,
	}
	if out.Edited {
		out.Note = settledFromDraftEditedNote
	}
	data, err := json.Marshal(out)
	if err != nil {
		return "", err
	}
	return string(data), nil
}
