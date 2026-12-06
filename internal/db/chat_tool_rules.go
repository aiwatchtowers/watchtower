package db

import (
	"fmt"
	"strings"
	"time"
)

// ChatToolRule is one "Allow always" rule of a chat's built-in tools
// (chat_tool_rules): Tool is Bash, Edit, Read, WebFetch or Skill, Pattern
// what the rule covers (a program, a folder, a host or a skill name).
type ChatToolRule struct {
	ID        int64  `json:"id"`
	Tool      string `json:"tool"`
	Pattern   string `json:"pattern"`
	CreatedAt string `json:"created_at"`
}

// AddChatToolRule records a rule. The same (tool, pattern) again is a no-op
// (the INSERT OR IGNORE of the spec, written as ON CONFLICT(tool, pattern)
// DO NOTHING so only the UNIQUE is ignored: OR IGNORE would also swallow the
// CHECK and drop an unknown tool silently), so two Allow always presses at
// once leave one row. An unknown tool is an error.
func (db *DB) AddChatToolRule(tool, pattern string) error {
	if strings.TrimSpace(pattern) == "" {
		return fmt.Errorf("adding chat tool rule: empty pattern")
	}
	if _, err := db.Exec(`INSERT INTO chat_tool_rules (tool, pattern, created_at) VALUES (?, ?, ?)
		ON CONFLICT(tool, pattern) DO NOTHING`,
		tool, pattern, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return fmt.Errorf("adding chat tool rule: %w", err)
	}
	return nil
}

// ListChatToolRules lists every rule, oldest first.
func (db *DB) ListChatToolRules() ([]ChatToolRule, error) {
	rows, err := db.Query(`SELECT id, tool, pattern, created_at FROM chat_tool_rules ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("listing chat tool rules: %w", err)
	}
	defer rows.Close()
	out := []ChatToolRule{}
	for rows.Next() {
		var r ChatToolRule
		if err := rows.Scan(&r.ID, &r.Tool, &r.Pattern, &r.CreatedAt); err != nil {
			return nil, fmt.Errorf("reading chat tool rule: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RemoveChatToolRule deletes one rule; false when it was already gone.
func (db *DB) RemoveChatToolRule(id int64) (bool, error) {
	res, err := db.Exec(`DELETE FROM chat_tool_rules WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("removing chat tool rule %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("removing chat tool rule %d: %w", id, err)
	}
	return n > 0, nil
}
