package conformance

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"watchtower/internal/harness"
)

// The transport suite's levels: the three LLM levels and the workbench
// session.
const levelSession = "session"

var llmLevels = []string{"batch", "stream", "chat"}

// matrix is the transport suite's resolved matrix
// (internal/transporttest/testdata/matrix.golden): one line per
// <row>/<level> <scenario> <status>.
type matrix struct {
	lines []matrixLine
}

type matrixLine struct {
	raw, row, level, scenario, status string
}

// readMatrix reads the matrix from the repository the test runs in.
func readMatrix() (*matrix, error) {
	root, err := repoRoot()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(root, "internal", "transporttest", "testdata", "matrix.golden")
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m := &matrix{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 3 {
			return nil, fmt.Errorf("%s: malformed line %q", path, line)
		}
		rowLevel := strings.Split(f[0], "/")
		if len(rowLevel) != 2 {
			return nil, fmt.Errorf("%s: malformed line %q", path, line)
		}
		m.lines = append(m.lines, matrixLine{raw: line, row: rowLevel[0], level: rowLevel[1], scenario: f[1], status: f[2]})
	}
	if len(m.lines) == 0 {
		return nil, fmt.Errorf("%s: no cells", path)
	}
	return m, sc.Err()
}

// repoRoot is the folder holding go.mod, above the test's working folder.
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("conformance: no go.mod above the working folder")
		}
		dir = parent
	}
}

// rowsOf is the matrix lines of the named suite rows, as written.
func (m *matrix) rowsOf(names []string) []string {
	var out []string
	for _, l := range m.lines {
		if slices.Contains(names, l.row) {
			out = append(out, l.raw)
		}
	}
	return out
}

// scenarios is every scenario the matrix has at the given level, any row.
func (m *matrix) scenarios(level string) []string {
	var out []string
	for _, l := range m.lines {
		if l.level == level && !slices.Contains(out, l.scenario) {
			out = append(out, l.scenario)
		}
	}
	slices.Sort(out)
	return out
}

// status is the module's verdict on (level, scenario) over its rows: pass
// when any row passes it, else the transport suite's own status (its
// unsupported, or a gap), else missing.
func (m *matrix) status(names []string, level, scenario string) string {
	var seen []string
	for _, l := range m.lines {
		if l.level == level && l.scenario == scenario && slices.Contains(names, l.row) {
			if l.status == statusPass {
				return statusPass
			}
			seen = append(seen, l.row+": "+l.status)
		}
	}
	if len(seen) == 0 {
		return "the transport suite has no cell " + level + " " + scenario + " for rows " + strings.Join(names, ", ")
	}
	return "transport suite " + strings.Join(seen, "; ")
}

// transportRows is the transport suite's row names of module id: the
// fixture's transport_rows (one name a line) when it has one, else the id.
func transportRows(id harness.ID, fx Fixtures) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(fx.Dir, "transport_rows"))
	if errors.Is(err, os.ErrNotExist) {
		return []string{string(id)}, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for line := range strings.SplitSeq(string(raw), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: names no row", filepath.Join(fx.Dir, "transport_rows"))
	}
	return out, nil
}

// llmCells are the 24 LLM scenarios at every level they run at, cell
// llm/<level>/<scenario>.
func llmCells(m *matrix, names []string) []cell {
	var out []cell
	for _, level := range llmLevels {
		for _, s := range m.scenarios(level) {
			out = append(out, cell{id: "llm/" + level + "/" + s, status: m.status(names, level, s)})
		}
	}
	return out
}
