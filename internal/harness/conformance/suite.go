// Package conformance is the harness conformance suite (spec
// 2026-12-13-harness-modules-design, "Conformance suite"): the same cells
// run against every registered module, for every facet it declares. A
// module is a row; each cell passes, or the module names it in
// Caps.Unsupported with a reason. The suite fails on an undeclared gap, on
// a declared cell that passes, and on a declared name it does not know.
//
// The transport half is the transport contract suite's own result: its 24
// LLM scenarios and 19 session scenarios run in internal/transporttest
// (TestTransportSuite, LLMTRANSPORT-01) against fake CLIs and servers that
// package's TestMain builds, and resolve into its matrix.golden. This
// suite reads the module's rows of that matrix (a module whose suite rows
// carry other names lists them in transport_rows) and holds every cell to
// the module's declarations; it does not run the scenarios a second time.
// The cells around them are run here, on the module itself: typed
// failures from recorded output, the session feed, plan usage and setup.
//
// Each module's row is pinned by internal/harness/<id>/testdata/conformance/
// cells.golden: its transport matrix rows byte for byte, then every cell's
// verdict. go test ./internal/harness/conformance -update rewrites it.
package conformance

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"watchtower/internal/agentlog"
	"watchtower/internal/harness"
)

// Fixtures is where a module's recorded inputs and goldens live:
// internal/harness/<id>/testdata/conformance.
type Fixtures struct{ Dir string }

// statusPass is a cell that passes; any other status says why it does not.
const statusPass = "pass"

// cell is one conformance check of a module: its id (a subtest path, e.g.
// failure/quota) and its status.
type cell struct {
	id, status string
}

// result is a module's evaluated row.
type result struct {
	// matrixRows are the module's lines of the transport suite's matrix,
	// byte for byte.
	matrixRows []string
	cells      []cell
	// goldens are the cells' own output files (feed entries, plan-usage
	// buckets) to compare or rewrite.
	goldens []golden
}

// golden is an output file a cell pins.
type golden struct {
	path string
	got  []byte
}

// Run runs the suite on h: one subtest per cell, each failing when the cell
// neither passes nor is declared unsupported (or is declared but passes),
// and the row's goldens.
func Run(t *testing.T, h harness.Harness, fx Fixtures) {
	t.Helper()
	r, err := evaluate(h, fx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	declared := h.Caps().Unsupported
	for _, c := range r.cells {
		t.Run(c.id, func(t *testing.T) {
			if p := judge(c, declared); p != "" {
				t.Error(p)
			}
		})
	}
	for _, p := range unknownDeclarations(r.cells, declared) {
		t.Error(p)
	}
	for _, g := range r.goldens {
		checkGolden(t, g)
	}
	checkGolden(t, golden{path: filepath.Join(fx.Dir, "cells.golden"), got: render(h.ID(), r, declared)})
}

// evaluate runs every cell of h's facets. tmp is a scratch folder the
// cells may write under.
func evaluate(h harness.Harness, fx Fixtures, tmp string) (*result, error) {
	m, err := readMatrix()
	if err != nil {
		return nil, err
	}
	names, err := transportRows(h.ID(), fx)
	if err != nil {
		return nil, err
	}
	r := &result{matrixRows: m.rowsOf(names)}
	if _, ok := harness.As[harness.LLM](h); ok {
		r.cells = append(r.cells, llmCells(m, names)...)
		r.cells = append(r.cells, failureCells(h, fx)...)
	}
	if _, ok := harness.As[harness.SessionAgent](h); ok {
		r.cells = append(r.cells, sessionCells(m, names)...)
	}
	if _, ok := harness.As[harness.Feed](h); ok {
		cells, gs := feedCells(h, fx, tmp)
		r.cells, r.goldens = append(r.cells, cells...), append(r.goldens, gs...)
	}
	if _, ok := harness.As[harness.PlanUsage](h); ok {
		cells, gs := planUsageCells(h, fx)
		r.cells, r.goldens = append(r.cells, cells...), append(r.goldens, gs...)
	} else if _, declared := h.Caps().Unsupported[planUsageCell]; declared {
		// A module that says why it has no plan limits keeps the cell in its row.
		r.cells = append(r.cells, cell{id: planUsageCell, status: "the module has no PlanUsage facet"})
	}
	if p, ok := harness.As[agentlog.AnalyticsPuller](h); ok {
		cells, gs := pulledAnalyticsCells(h.ID(), p, fx, tmp)
		r.cells, r.goldens = append(r.cells, cells...), append(r.goldens, gs...)
	}
	if d, ok := harness.As[agentlog.SessionLogs](h); ok {
		cells, gs := analyticsCells(d, fx)
		r.cells, r.goldens = append(r.cells, cells...), append(r.goldens, gs...)
	}
	if c, ok := harness.As[harness.Coach](h); ok {
		r.cells = append(r.cells, coachCells(c)...)
	}
	r.cells = append(r.cells, setupCells(h, fx, tmp)...)
	slices.SortFunc(r.cells, func(a, b cell) int { return strings.Compare(a.id, b.id) })
	return r, nil
}

// judge is c's failure given the module's declarations, "" when it holds.
func judge(c cell, declared map[string]string) string {
	reason, isDeclared := declared[c.id]
	switch {
	case isDeclared && reason == "":
		return c.id + ": declared unsupported with no reason: say why in Caps.Unsupported"
	case c.status == statusPass && isDeclared:
		return c.id + ": passes, but Caps.Unsupported declares it: drop the declaration"
	case c.status != statusPass && !isDeclared:
		return c.id + ": undeclared gap (" + c.status + "): make it pass or declare it in Caps.Unsupported with a reason"
	}
	return ""
}

// unknownDeclarations are the declared names that are no cell of the row.
func unknownDeclarations(cells []cell, declared map[string]string) []string {
	var out []string
	for id := range declared {
		if !slices.ContainsFunc(cells, func(c cell) bool { return c.id == id }) {
			out = append(out, id+": Caps.Unsupported names no cell of the suite for this module")
		}
	}
	slices.Sort(out)
	return out
}

// judgeAll is every problem of the row, in cell order.
func judgeAll(cells []cell, declared map[string]string) []string {
	var out []string
	for _, c := range cells {
		if p := judge(c, declared); p != "" {
			out = append(out, p)
		}
	}
	return append(out, unknownDeclarations(cells, declared)...)
}

// render is the row's cells.golden.
func render(id harness.ID, r *result, declared map[string]string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "# Conformance row of harness %s (internal/harness/conformance).\n", id)
	b.WriteString("# Regenerate with: go test ./internal/harness/conformance -update\n")
	b.WriteString("# The transport suite's matrix rows of this harness, byte for byte\n")
	b.WriteString("# (internal/transporttest/testdata/matrix.golden):\n")
	for _, line := range r.matrixRows {
		b.WriteString(line + "\n")
	}
	b.WriteString("# Cells: pass, or unsupported with the module's reason.\n")
	for _, c := range r.cells {
		switch reason, ok := declared[c.id]; {
		case c.status == statusPass && !ok:
			fmt.Fprintf(&b, "%s pass\n", c.id)
		case c.status != statusPass && ok:
			fmt.Fprintf(&b, "%s unsupported: %s\n", c.id, reason)
		default:
			fmt.Fprintf(&b, "%s FAIL: %s\n", c.id, judge(c, declared))
		}
	}
	return b.Bytes()
}

// updating reports go test's -update flag (conformance_test.go defines it;
// this package registers no flag of its own).
func updating() bool {
	f := flag.Lookup("update")
	return f != nil && f.Value.String() == "true"
}

// checkGolden compares g with its file byte for byte, or rewrites the file
// under -update.
func checkGolden(t *testing.T, g golden) {
	t.Helper()
	if updating() {
		if err := os.MkdirAll(filepath.Dir(g.path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(g.path, g.got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(g.path)
	if err != nil {
		t.Errorf("%v (run go test ./internal/harness/conformance -update)", err)
		return
	}
	if !bytes.Equal(want, g.got) {
		t.Errorf("%s differs from the suite's result (go test ./internal/harness/conformance -update, then review the diff):\n--- want\n%s\n--- got\n%s", g.path, want, g.got)
	}
}

// readFixture is a file of the module's fixtures, "" status when it is
// there, else the cell's status naming the missing file.
func readFixture(fx Fixtures, name string) ([]byte, string) {
	path := filepath.Join(fx.Dir, filepath.FromSlash(name))
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "no recorded fixture " + path
	}
	return raw, ""
}
