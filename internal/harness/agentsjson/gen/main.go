// Command gen writes the bundled agent_capabilities.json, the modules'
// provider rows (internal/providers/caps/module_rows.json), the Desktop's
// generated Swift (the bundled registry string and the tests' agent
// fixtures) and the chat's sign-in commands from the harness registry (`make gen-agents`); -check compares
// instead and exits 1 when a file is out of date (`make gen-interface-check`).
package main

import (
	"flag"
	"fmt"
	"os"

	"watchtower/internal/harness/agentsjson"
	_ "watchtower/internal/harness/all"
)

func main() {
	root := flag.String("root", ".", "the repository root")
	check := flag.Bool("check", false, "compare instead of writing; exit 1 when a file differs")
	flag.Parse()
	stale, err := agentsjson.Sync(*root, !*check)
	if err != nil {
		fmt.Fprintln(os.Stderr, "gen-agents:", err)
		os.Exit(1)
	}
	if *check && len(stale) > 0 {
		fmt.Fprintf(os.Stderr, "gen-agents: %v out of date; run make gen-agents\n", stale)
		os.Exit(1)
	}
}
