package cmd

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"watchtower/internal/db"
)

// `watchtower chat-rules` lists and removes the owner's "Allow always"
// rules for a chat's built-in tools (chat_tool_rules, spec
// 2026-12-03-chat-workbench-parity §2). Settings → Assistant reads the list
// and runs remove; the Desktop never writes the table itself. There is no
// add verb: only an owner press on a chat card writes a rule
// (`actions approve --always`, the phone's chat_action_answer).

var chatRulesListFlagJSON bool

func init() {
	rules := &cobra.Command{
		Use:   "chat-rules",
		Short: "The commands, folders and sites a chat may use without asking (its Allow always rules)",
	}
	list := &cobra.Command{
		Use:   "list",
		Short: "List the Allow always rules",
		Args:  cobra.NoArgs,
		RunE:  runChatRulesList,
	}
	list.Flags().BoolVar(&chatRulesListFlagJSON, "json", false, "print JSON")
	remove := &cobra.Command{
		Use:   "remove <id>",
		Short: "Remove an Allow always rule: a chat asks again from its next call",
		Args:  cobra.ExactArgs(1),
		RunE:  runChatRulesRemove,
	}
	rules.AddCommand(list, remove)
	rootCmd.AddCommand(rules)
}

// chatRulesJSON is `chat-rules list --json` (keys pinned by
// TestChatRulesCLI_ListRemoveJSON; Settings → Assistant reads it).
type chatRulesJSON struct {
	OK    bool              `json:"ok"`
	Rules []db.ChatToolRule `json:"rules"`
}

func openChatRulesDB() (*db.DB, error) {
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return nil, err
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}
	return database, nil
}

func runChatRulesList(cmd *cobra.Command, _ []string) error {
	database, err := openChatRulesDB()
	if err != nil {
		return err
	}
	defer database.Close()
	rules, err := database.ListChatToolRules()
	if err != nil {
		return err
	}
	if chatRulesListFlagJSON {
		return writeJSON(cmd.OutOrStdout(), chatRulesJSON{OK: true, Rules: rules})
	}
	w := cmd.OutOrStdout()
	if len(rules) == 0 {
		fmt.Fprintln(w, "No Allow always rules: every gated call in a chat asks.")
		return nil
	}
	for _, r := range rules {
		fmt.Fprintf(w, "  %d  %-8s  %s  (%s)\n", r.ID, r.Tool, r.Pattern, r.CreatedAt)
	}
	return nil
}

// runChatRulesRemove deletes one rule. A rule already gone (removed twice,
// from two windows) is not an error: the outcome the owner asked for holds.
func runChatRulesRemove(cmd *cobra.Command, args []string) error {
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil || id <= 0 {
		return fmt.Errorf("invalid rule id %q (see watchtower chat-rules list)", args[0])
	}
	database, err := openChatRulesDB()
	if err != nil {
		return err
	}
	defer database.Close()
	removed, err := database.RemoveChatToolRule(id)
	if err != nil {
		return err
	}
	if !removed {
		fmt.Fprintf(cmd.OutOrStdout(), "Rule %d was already gone.\n", id)
		return nil
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Rule %d removed: a chat asks again from its next call.\n", id)
	return nil
}
