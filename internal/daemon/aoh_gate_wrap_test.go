package daemon

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gatedPhaseCalls are the lease-gated phases (AOH spec §6.1) by the method
// runSync and startupCalendarSync call, with the name each passes to
// leaseAllows. A new gated phase is added here.
var gatedPhaseCalls = map[string]string{
	"phaseSlackSync":        "slack",
	"phaseReactionCommands": "reaction-commands",
	"phaseCalendarSync":     "calendar",
	"phaseCalDAVSync":       "caldav",
	"phaseGmailSync":        "gmail",
	"phaseImapSync":         "imap",
	"phaseJiraSync":         "jira",
	"phaseLinearSync":       "linear",
	"phaseAtlassianPDR":     "atlassian-pdr",
	"phaseChannelDigests":   "digests",
	"phaseUnsnooze":         "unsnooze",
	"phaseApprovalSweep":    "approval-sweep",
	"phaseWatchSlot":        "watch-slot",
	"phaseTrackMyThreads":   "tracks",
	"phasePeopleCards":      "people",
	"autoMarkRead":          "auto-mark-read",
	"phaseInbox":            "inbox",
	"phaseWaitingForMe":     "waiting-for-me",
	"phaseStreamDigests":    "stream-digests",
	"phaseIdeaFinder":       "ideas",
	"phaseNextStep":         "next-step",
	"phaseMorningBrief":     "morning-brief",
	"phaseHistoryBackfill":  "history-backfill",
}

// TestAOHGatedPhasesWrapped (AOH-01's structural half): every call of a
// gated phase in runSync and startupCalendarSync sits in the body of an
// `if` whose condition asks d.leaseAllows with that phase's name, and every
// gated phase is called there. TestAOH01_NoLeaseNoPhaseWrites sees only the
// phases its fixtures give data to; this sees all of them, so a dropped
// wrap on any one fails here.
func TestAOHGatedPhasesWrapped(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "daemon.go", nil, 0)
	require.NoError(t, err)
	seen := map[string]bool{}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || (fn.Name.Name != "runSync" && fn.Name.Name != "startupCalendarSync") {
			continue
		}
		var stack []ast.Node
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "d" {
					if name, gated := gatedPhaseCalls[sel.Sel.Name]; gated {
						seen[sel.Sel.Name] = true
						assert.True(t, wrappedByLease(stack, name), "%s: d.%s is not inside `if d.leaseAllows(%q)`",
							fset.Position(sel.Pos()), sel.Sel.Name, name)
					}
				}
			}
			stack = append(stack, n)
			return true
		})
	}
	for method := range gatedPhaseCalls {
		assert.True(t, seen[method], "gated phase d.%s is not called from runSync or startupCalendarSync", method)
	}
}

// wrappedByLease reports whether an `if` on the path (stack, outermost
// first) holds the node in its body and asks leaseAllows(name).
func wrappedByLease(stack []ast.Node, name string) bool {
	for i := len(stack) - 2; i >= 0; i-- {
		ifs, ok := stack[i].(*ast.IfStmt)
		if !ok || stack[i+1] != ifs.Body {
			continue
		}
		if asksLease(ifs.Cond, name) {
			return true
		}
	}
	return false
}

// asksLease reports whether cond is `d.leaseAllows("name")`, or an &&
// whose one side is (recursively): the body then runs only while the lease
// allows. A negation, an ||, or the call nested anywhere else does not
// count.
func asksLease(cond ast.Expr, name string) bool {
	switch e := cond.(type) {
	case *ast.ParenExpr:
		return asksLease(e.X, name)
	case *ast.BinaryExpr:
		return e.Op == token.LAND && (asksLease(e.X, name) || asksLease(e.Y, name))
	case *ast.CallExpr:
		sel, ok := e.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "leaseAllows" || len(e.Args) != 1 {
			return false
		}
		lit, ok := e.Args[0].(*ast.BasicLit)
		if !ok {
			return false
		}
		s, err := strconv.Unquote(lit.Value)
		return err == nil && s == name
	}
	return false
}
