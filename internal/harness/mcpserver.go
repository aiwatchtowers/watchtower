package harness

import (
	"slices"
	"strings"
)

// trackerServers are fragments of MCP server names for shared trackers and
// wikis. Watchman's outward row reads them, and a module whose agent joins
// server and tool in one name finds the end of the server's part by them.
var trackerServers = []string{"atlassian", "jira", "confluence", "linear", "github"}

// TrackerServer reports an MCP server's name, or a part of one, that names a
// shared tracker or wiki, in any case.
func TrackerServer(name string) bool {
	name = strings.ToLower(name)
	return slices.ContainsFunc(trackerServers, func(f string) bool { return strings.Contains(name, f) })
}
