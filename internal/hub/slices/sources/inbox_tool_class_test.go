package sources

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/tools"
	"watchtower/internal/tower/api"
)

// approvalsIn collects every approval object (one with "tool" and
// "args_sha256") anywhere in a decoded record.
func approvalsIn(v any, out *[]map[string]any) {
	switch x := v.(type) {
	case map[string]any:
		if _, ok := x["tool"]; ok {
			if _, ok := x["args_sha256"]; ok {
				*out = append(*out, x)
			}
		}
		for _, e := range x {
			approvalsIn(e, out)
		}
	case []any:
		for _, e := range x {
			approvalsIn(e, out)
		}
	}
}

// TestHubApprovalCarriesToolClass: an approval card the hub publishes to the
// phone carries its tool's neutral class, so a phone keys on tool_class,
// not on the stored tool name; a tool with no class carries "" (so only an
// older tower leaves the key out).
func TestHubApprovalCarriesToolClass(t *testing.T) {
	connector := 0
	for _, c := range inboxCases(t) {
		if c.Opts.Folder != nil || c.Opts.Limit != 0 || c.Opts.Day != "" || c.Opts.TZ != "" || c.Opts.HistoryBefore != "" {
			continue
		}
		now, err := time.Parse(time.RFC3339, c.Now)
		if err != nil {
			t.Fatal(err)
		}
		d := db.OpenTestDB(t)
		for _, stmt := range c.Seed {
			exec(t, d, stmt)
		}
		build := func(ctx context.Context, o inboxfeed.Options) (api.Feed, error) {
			o.DisabledFeatures = c.DisabledFeatures
			return inboxfeed.Build(ctx, d, o)
		}
		_, cards := inboxItems(t, InboxSource(build, func() time.Time { return now }))
		for id, payload := range cards {
			var v any
			if err := json.Unmarshal(payload, &v); err != nil {
				t.Fatalf("%s/%s: %v", c.Name, id, err)
			}
			var aps []map[string]any
			approvalsIn(v, &aps)
			for _, ap := range aps {
				tool, _ := ap["tool"].(string)
				class, has := ap["tool_class"]
				want := ""
				if slices.Contains(tools.ConnectorCallTools(), tool) {
					connector++
					want = tools.ToolClassConnectorCall
				}
				if !has || class != want {
					t.Errorf("%s/%s: %s has tool_class %v (present %v), want %q", c.Name, id, tool, class, has, want)
				}
			}
		}
	}
	if connector == 0 {
		t.Fatal("no connector-call approval in the feed fixture")
	}
}
