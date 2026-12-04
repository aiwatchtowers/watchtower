package tools

import (
	"context"
	"fmt"

	"watchtower/internal/db"
)

// ListWorkbenchesTool is the read tool a chat calls to find a workbench's
// id for a workbench tool's workbench_id argument.
const ListWorkbenchesTool = "list_workbenches"

// workbenchListItem is one row of list_workbenches.
type workbenchListItem struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	HomeFolder string `json:"home_folder"`
}

// NewListWorkbenches lists the owner's workbenches (spec
// 2026-12-03-chat-workbench-parity-design §1): a chat with no workbench of
// its own names one by id in a workbench tool's workbench_id — "put this on
// the watchtower board" from the main chat. Every chat surface; the owner's
// own workbenches, not company data.
func NewListWorkbenches() *Tool {
	return &Tool{
		Name: ListWorkbenchesTool,
		Description: "List the owner's workbenches: id, name and home folder. Pass a workbench's id as " +
			"workbench_id to a workbench tool (workbench_board, create_targets, update_target, ask_owner, " +
			"add_comment, …) when this chat is not bound to a workbench.",
		InputSchema: mustSchema[emptyArgs](ListWorkbenchesTool),
		Access:      AccessRead,
		Surfaces:    AllChatSurfaces(),
		Execute: func(_ context.Context, d *db.DB, _ Call) (any, error) {
			benches, err := d.ListWorkbenches()
			if err != nil {
				return nil, fmt.Errorf("listing workbenches: %w", err)
			}
			out := make([]workbenchListItem, 0, len(benches))
			for _, b := range benches {
				out = append(out, workbenchListItem{ID: b.ID, Name: b.Name, HomeFolder: b.FolderPath})
			}
			return out, nil
		},
	}
}
