package dbshell

import (
	"fmt"
	"strings"
)

// DotKind is a dot-command.
type DotKind int

const (
	DotTables DotKind = iota
	DotSchema
	DotMode
	DotTimer
	DotQuit
)

// Dot is a parsed dot-command line.
type Dot struct {
	Kind DotKind
	// Table is .schema's optional table name.
	Table string
	// Mode is .mode's output mode.
	Mode Mode
	// Timer is .timer's on (true) or off.
	Timer bool
}

// IsDot reports whether line is a dot-command: its first non-blank
// character is a dot. The shell asks only at the start of a statement.
func IsDot(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), ".")
}

// ParseDot parses one dot-command line: .tables, .schema [table],
// .mode table|tsv|json, .timer on|off, .quit or .exit. Any other command is
// an "unknown command" error; a known one with the wrong arguments says
// what it takes.
func ParseDot(line string) (Dot, error) {
	f := strings.Fields(line)
	if len(f) == 0 {
		return Dot{}, fmt.Errorf("unknown command %q", strings.TrimSpace(line))
	}
	name, args := f[0], f[1:]
	switch name {
	case ".tables":
		if len(args) > 0 {
			return Dot{}, fmt.Errorf(".tables takes no argument")
		}
		return Dot{Kind: DotTables}, nil
	case ".schema":
		switch len(args) {
		case 0:
			return Dot{Kind: DotSchema}, nil
		case 1:
			return Dot{Kind: DotSchema, Table: args[0]}, nil
		}
		return Dot{}, fmt.Errorf(".schema takes at most one table name")
	case ".mode":
		if len(args) == 1 {
			if m, err := ParseMode(args[0]); err == nil {
				return Dot{Kind: DotMode, Mode: m}, nil
			}
		}
		return Dot{}, fmt.Errorf(".mode needs one of table, tsv, json")
	case ".timer":
		if len(args) == 1 && (args[0] == "on" || args[0] == "off") {
			return Dot{Kind: DotTimer, Timer: args[0] == "on"}, nil
		}
		return Dot{}, fmt.Errorf(".timer needs on or off")
	case ".quit", ".exit":
		if len(args) > 0 {
			return Dot{}, fmt.Errorf("%s takes no argument", name)
		}
		return Dot{Kind: DotQuit}, nil
	}
	return Dot{}, fmt.Errorf("unknown command %q", name)
}

// Query is the SQL behind .tables (one column, name) and .schema (one
// column, sql), with its arguments; "" for the other commands.
func (d Dot) Query() (string, []any) {
	switch d.Kind {
	case DotTables:
		return `SELECT name FROM sqlite_schema WHERE type IN ('table', 'view') AND name NOT LIKE 'sqlite_%' ORDER BY name`, nil
	case DotSchema:
		const q = `SELECT sql FROM sqlite_schema WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%'`
		const order = ` ORDER BY tbl_name, type DESC, name`
		if d.Table != "" {
			return q + ` AND tbl_name = ?` + order, []any{d.Table}
		}
		return q + order, nil
	case DotMode, DotTimer, DotQuit:
	}
	return "", nil
}
