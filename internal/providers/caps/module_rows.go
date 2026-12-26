package caps

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
)

// ModuleRow is the provider row of a harness module that declares its own
// (the harness.ProviderRow facet) instead of having one written by hand in
// this package's table and in the provider registry.
//
// Both tables sit below the modules and must know every provider in a binary
// that links no module too, so they read module_rows.json: `make gen-agents`
// writes it from the registered modules, and TestGenAgentsUpToDate and
// `make gen-interface-check` fail on a stale one. In a merge conflict take
// either side whole, then run `make gen-agents`.
type ModuleRow struct {
	ID            string       `json:"id"`
	DisplayName   string       `json:"display_name"`
	Kind          string       `json:"kind"`
	DefaultLight  string       `json:"default_light"`
	DefaultStrong string       `json:"default_strong"`
	LiveModels    bool         `json:"live_models"`
	KnownModels   []string     `json:"known_models,omitempty"`
	ReportName    string       `json:"report_name"`
	ReportOption  string       `json:"report_option"`
	Subscription  Subscription `json:"subscription"`
	// Caps is the module's own Caps().LLM; the generator fills it and ID.
	Caps Capabilities `json:"caps"`
}

// Subscription is how the consent text names a provider that runs on the
// owner's own plan.
type Subscription struct {
	// AgentName is the agent the owner runs ("Claude Code").
	AgentName string `json:"agent_name,omitempty"`
	// Plan is the plan its runs draw on ("your Claude subscription").
	Plan string `json:"plan,omitempty"`
	// Usage completes "These runs use …": the plan and the limits the runs
	// count toward.
	Usage string `json:"usage,omitempty"`
	// Limit names whose usage limit a switch to the reserve follows
	// ("Claude's").
	Limit string `json:"limit,omitempty"`
}

//go:embed module_rows.json
var moduleRowsJSON []byte

// moduleRows are the embedded rows, already in table. A bad file is a bug of
// the build and stops the program at start.
var moduleRows = func() []ModuleRow {
	rows, err := parseModuleRows(moduleRowsJSON)
	if err != nil {
		panic("caps: module_rows.json: " + err.Error())
	}
	return rows
}()

func init() {
	if err := addModuleRows(table, moduleRows); err != nil {
		panic("caps: module_rows.json: " + err.Error())
	}
}

// ModuleRows is the modules' own rows, in the harness registry's order.
func ModuleRows() []ModuleRow { return append([]ModuleRow(nil), moduleRows...) }

func parseModuleRows(raw []byte) ([]ModuleRow, error) {
	var rows []ModuleRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.ID == "" || r.DisplayName == "" || r.Caps == (Capabilities{}) {
			return nil, fmt.Errorf("row %q lacks an id, a display name or capabilities", r.ID)
		}
	}
	return rows, nil
}

// addModuleRows puts rows into into; an id that has a row already is refused,
// so no module takes over another provider.
func addModuleRows(into map[string]Capabilities, rows []ModuleRow) error {
	var errs []error
	for _, r := range rows {
		if _, taken := into[r.ID]; taken {
			errs = append(errs, fmt.Errorf("a second row for %q", r.ID))
			continue
		}
		into[r.ID] = r.Caps
	}
	return errors.Join(errs...)
}
