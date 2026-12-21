package planusage

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// browserKeychainFile is the one file PLANUSAGE-01 lets name
// find-generic-password (see markerExemptions).
const browserKeychainFile = "internal/agentbrowser/keychain.go"

// browserSafeStorageServices are the Keychain services the agent browser's
// cookie import may read: a browser's own Safe Storage key, nothing else.
var browserSafeStorageServices = map[string]bool{
	"Chrome Safe Storage": true,
}

// browserKeychainProblems checks the source of browserKeychainFile: it names
// no Claude marker; every "find-generic-password" is a direct argument of a
// call whose later arguments are all string literals (no variable, format,
// concatenation or ... spread) and which passes exactly one "-s" followed by
// an allowlisted service; and every "-s" in the file is such a service flag.
// It returns nil only when it found at least one Keychain read.
func browserKeychainProblems(src []byte) []string {
	var problems []string
	for _, m := range credentialMarkers {
		if m != "find-generic-password" && strings.Contains(string(src), m) {
			problems = append(problems, "names Claude marker "+m)
		}
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "keychain.go", src, parser.SkipObjectResolution)
	if err != nil {
		return append(problems, "parse: "+err.Error())
	}
	strLit := func(e ast.Expr) (string, bool) {
		lit, ok := e.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return "", false
		}
		v, err := strconv.Unquote(lit.Value)
		return v, err == nil
	}
	checked := map[*ast.BasicLit]bool{}
	reads := 0
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		at := -1
		for i, a := range call.Args {
			if v, ok := strLit(a); ok && v == "find-generic-password" {
				at = i
				break
			}
		}
		if at < 0 {
			return true
		}
		reads++
		pos := fset.Position(call.Pos()).Line
		if call.Ellipsis.IsValid() {
			problems = append(problems, fmt.Sprintf("line %d: Keychain read spreads its arguments", pos))
		}
		checked[call.Args[at].(*ast.BasicLit)] = true
		services := 0
		for i := at + 1; i < len(call.Args); i++ {
			v, ok := strLit(call.Args[i])
			if !ok {
				problems = append(problems, fmt.Sprintf("line %d: Keychain read argument %d is not a string literal", pos, i))
				continue
			}
			if v != "-s" {
				continue
			}
			checked[call.Args[i].(*ast.BasicLit)] = true
			services++
			if i+1 >= len(call.Args) {
				problems = append(problems, fmt.Sprintf("line %d: -s without a service", pos))
				continue
			}
			if svc, ok := strLit(call.Args[i+1]); !ok || !browserSafeStorageServices[svc] {
				problems = append(problems, fmt.Sprintf("line %d: service %q is not an allowlisted browser Safe Storage service", pos, svc))
			}
		}
		if services != 1 {
			problems = append(problems, fmt.Sprintf("line %d: Keychain read passes %d -s services, want exactly 1", pos, services))
		}
		return true
	})
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || checked[lit] {
			return true
		}
		if v, ok := strLit(lit); ok && (v == "find-generic-password" || v == "-s") {
			problems = append(problems, fmt.Sprintf("line %d: %q outside a checked Keychain read call", fset.Position(lit.Pos()).Line, v))
		}
		return true
	})
	if reads == 0 && len(problems) == 0 {
		problems = append(problems, "no find-generic-password call found: the guard would prove nothing")
	}
	return problems
}

// PLANUSAGE-01 guard: the one file exempt from the find-generic-password scan
// reads only literal browser Safe Storage services and names no Claude marker.
func TestPlanUsage01_BrowserKeychainServicesOnly(t *testing.T) {
	wrap := func(body string) []byte {
		return []byte("package agentbrowser\n\nfunc f(svc string, args []string) {\n" + body + "\n}\n")
	}
	ok := `run(ctx, securityPath, "find-generic-password", "-w", "-s", "Chrome Safe Storage")`
	require.Empty(t, browserKeychainProblems(wrap(ok)), "the shipped call shape passes")
	for name, body := range map[string]string{
		"variable service":      `run(ctx, securityPath, "find-generic-password", "-w", "-s", svc)`,
		"formatted service":     `run(ctx, securityPath, "find-generic-password", "-w", "-s", fmt.Sprintf("%s Safe Storage", svc))`,
		"concatenated service":  `run(ctx, securityPath, "find-generic-password", "-w", "-s", "Chrome "+"Safe Storage")`,
		"non-allowlisted":       `run(ctx, securityPath, "find-generic-password", "-w", "-s", "Claude Code")`,
		"no service":            `run(ctx, securityPath, "find-generic-password", "-w")`,
		"two services":          `run(ctx, securityPath, "find-generic-password", "-s", "Chrome Safe Storage", "-s", "Chrome Safe Storage")`,
		"trailing -s":           `run(ctx, securityPath, "find-generic-password", "-w", "-s")`,
		"variable extra arg":    `run(ctx, securityPath, "find-generic-password", "-w", "-s", "Chrome Safe Storage", svc)`,
		"spread args":           `run(ctx, securityPath, "find-generic-password", args...)`,
		"marker in a variable":  `cmd := "find-generic-password"; run(ctx, securityPath, cmd, "-s", "Chrome Safe Storage")`,
		"-s outside the read":   ok + "\n" + `run(ctx, securityPath, "find-internet-password", "-s", svc)`,
		"Claude marker comment": ok + "\n// Claude Code-credentials",
		"no read at all":        `run(ctx, securityPath, "help")`,
	} {
		assert.NotEmpty(t, browserKeychainProblems(wrap(body)), name)
	}

	src, err := os.ReadFile(filepath.Join(moduleRoot(t), filepath.FromSlash(browserKeychainFile)))
	require.NoError(t, err)
	assert.Empty(t, browserKeychainProblems(src), "%s may read only literal browser Safe Storage services", browserKeychainFile)
}
