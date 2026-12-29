package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/ownerconfirm"
	"watchtower/internal/reviewdiff"
)

// askOwnerDesktop is the Desktop round trip; tests replace it.
var askOwnerDesktop = ownerconfirm.Ask

// confirmWithOwner is AGENT-07's second step (board #568, owner decision
// ask #357, variant A): after refuseUnderAgent let a process without an
// agent marker through, an owner-only gesture still runs only when the owner
// confirms it in the running Watchtower Desktop. The CLI sends the request
// over the workspace's socket, checks that the process answering is the
// Watchtower app signed by this CLI's own team (ownerconfirm.Ask), and waits
// for the owner's click. No Desktop, a peer that fails the check, or any
// other error is a refusal — there is no fallback. The Desktop answers the
// commands it started itself without a window. detail is shown in the window
// in full (the args, the recipe, the lesson, the hunk).
//
// It protects against an agent talked into running the command (a prompt
// injection), not against a malicious program running as the owner, which
// can write the database itself.
func confirmWithOwner(verb, detail string) error {
	ctx, cancel := context.WithTimeout(context.Background(), ownerconfirm.Wait)
	defer cancel()
	rep, err := askOwnerDesktop(ctx, ownerConfirmSocket(), ownerconfirm.Request{
		Verb: verb, Detail: detail, Args: os.Args[1:],
	})
	switch {
	case errors.Is(err, ownerconfirm.ErrNoDesktop):
		return fmt.Errorf("refusing to %s: open Watchtower to confirm this — the owner confirms it in Watchtower Desktop, "+
			"which is not running for this workspace", verb)
	case err != nil:
		return fmt.Errorf("refusing to %s: %w", verb, err)
	case rep.Decision != ownerconfirm.Confirmed:
		why := "the owner did not confirm it in Watchtower Desktop"
		if rep.Reason != "" {
			why = rep.Reason
		}
		return fmt.Errorf("refusing to %s: %s", verb, why)
	}
	return nil
}

// requireOwner is refuseUnderAgent then confirmWithOwner, for a gesture whose
// window needs no detail read from the database.
func requireOwner(verb string) error {
	if err := refuseUnderAgent(verb); err != nil {
		return err
	}
	return confirmWithOwner(verb, "")
}

// ownerConfirmSocket is the Desktop's socket for the workspace this command
// works on; "" (no Desktop) when the config cannot be read.
func ownerConfirmSocket() string {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return ""
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if cfg.ValidateWorkspace() != nil {
		return ""
	}
	return ownerconfirm.SocketPath(cfg.DBPath())
}

// detailUnavailable is the window's text when a detail cannot be built: the
// owner sees that something is missing and why, never an empty detail.
func detailUnavailable(err error) string {
	return "details could not be loaded: " + err.Error()
}

// actionConfirmDetail is what the window shows for the action idArg names:
// its tool, its stored args and the --patch edits, unclipped.
func actionConfirmDetail(idArg string) string {
	id, err := parseActionID(idArg)
	if err != nil {
		return detailUnavailable(err)
	}
	database, err := openDBFromConfig()
	if err != nil {
		return detailUnavailable(err)
	}
	defer database.Close()
	row, err := database.GetAgentAction(id)
	if err == nil && row == nil {
		err = fmt.Errorf("no action #%d", id)
	}
	if err != nil {
		return detailUnavailable(err)
	}
	detail := fmt.Sprintf("Action #%d — %s\nArgs: %s", id, row.Tool, row.ArgsJSON)
	if actionsFlagPatch != "" {
		detail += "\nWith your edits: " + actionsFlagPatch
	}
	return detail
}

// recipeConfirmDetail is the window's text for an automation: where its
// recipe lives and the whole recipe — frontmatter (trigger, budgets,
// permissions, outputs) and script.
func recipeConfirmDetail(a *db.Automation) string {
	if a == nil {
		return detailUnavailable(errors.New("no automation"))
	}
	return fmt.Sprintf("Automation #%d %q (%s)\nTrigger: %s %s\nPermissions: %s\nOutputs: %s\n\n%s",
		a.ID, a.Name, a.Path, a.TriggerKind, a.TriggerSpec, a.PermissionsJSON, a.OutputsJSON, a.RecipeText)
}

// automationConfirmDetail reads the automation arg names for the window.
func automationConfirmDetail(arg string) string {
	detail, _, err := automationConfirmDetailHash(arg)
	if err != nil {
		return detailUnavailable(err)
	}
	return detail
}

// automationConfirmDetailHash is automationConfirmDetail with the content hash
// of the text the window shows, or the error that kept it from being read.
func automationConfirmDetailHash(arg string) (detail, contentHash string, err error) {
	id, err := parseAutomationID("automation id", arg)
	if err != nil {
		return "", "", err
	}
	database, err := openDBFromConfig()
	if err != nil {
		return "", "", err
	}
	defer database.Close()
	a, err := database.GetAutomation(id)
	if err != nil {
		return "", "", err
	}
	return recipeConfirmDetail(a), a.ContentHash, nil
}

// inboxReplyConfirmDetail is the window's text for a Reply press: the
// automation, the card's title and the button's label and value.
func inboxReplyConfirmDetail(database *db.DB, outputID int64, index int) string {
	o, err := database.GetAutomationOutput(outputID)
	if err != nil {
		return detailUnavailable(err)
	}
	actions, err := flattenedCardActions(o)
	if err != nil {
		return detailUnavailable(err)
	}
	if index < 0 || index >= len(actions) {
		return detailUnavailable(fmt.Errorf("inbox card %d has no button %d", outputID, index))
	}
	a, err := database.GetAutomation(o.AutomationID)
	if err != nil {
		return detailUnavailable(err)
	}
	name := a.Name
	if name == "" {
		name = a.Slug
	}
	act := actions[index]
	// Title and label are recipe-written: quoted, so a newline in either
	// cannot add a line that reads as the window's own.
	return fmt.Sprintf("Automation #%d %q\nCard: %q\nButton: %q (sends %q)", a.ID, name, o.Title, act.Label, act.Reply)
}

// lessonConfirmDetail is the window's text for the --lesson of a workbench.
func lessonConfirmDetail(database *db.DB, workbenchID int64) string {
	l, err := database.GetReviewLesson(workbenchID, reviewFlagLesson)
	if err == nil && l == nil {
		err = fmt.Errorf("lesson %d is not on this workbench", reviewFlagLesson)
	}
	if err != nil {
		return detailUnavailable(err)
	}
	return "Lesson (" + l.Lens + "):\n\n" + l.Text
}

// confirmSaveWithOwner asks the owner before `automations save --confirm-hash`
// writes (the window shows the recipe file); a plain save does not ask.
func confirmSaveWithOwner(t saveTarget, data []byte) error {
	if autoFlags.ConfirmHash == "" {
		return nil
	}
	detail := fmt.Sprintf("Recipe file %s (saved to %s):\n\n%s", autoFlags.File, t.path, data)
	return confirmWithOwner("confirm an automation", detail)
}

// hunkConfirmDetail is the window's text for an Undo: the file and the hunk.
func hunkConfirmDetail(d reviewdiff.Diff, hunkID string) string {
	for _, f := range d.Files {
		for _, h := range f.Hunks {
			if h.ID == hunkID {
				return f.Path + "\n" + h.Header + "\n" + strings.Join(h.Lines, "\n")
			}
		}
	}
	return detailUnavailable(fmt.Errorf("hunk %q is not in this round's diff", hunkID))
}
