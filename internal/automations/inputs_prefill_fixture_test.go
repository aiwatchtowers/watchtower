package automations

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestStartFormPrefillFixture_FitsMatchesValidateInput pins the shared
// prefill fixture the Mac (WatchtowerCore) and the phone (Kit) test their
// StartFormPrefill against: a remembered value is taken (its key's "want"
// equals it) exactly when ValidateInput accepts it for that one field, so the
// Swift "fits" rule cannot drift from the Go validator.
func TestStartFormPrefillFixture_FitsMatchesValidateInput(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(wd, "..", "..", "WatchtowerKit", "Tests", "Fixtures", "automations",
		"start_form_prefill_cases.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []struct {
			Name       string         `json:"name"`
			Schema     []InputField   `json:"schema"`
			Remembered map[string]any `json:"remembered"`
			Want       map[string]any `json:"want"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) < 10 {
		t.Fatalf("fixture has %d cases", len(doc.Cases))
	}
	checked := 0
	for _, c := range doc.Cases {
		for _, f := range c.Schema {
			v, ok := c.Remembered[f.Key]
			if !ok {
				continue
			}
			raw, err := json.Marshal(map[string]any{f.Key: v})
			if err != nil {
				t.Fatal(err)
			}
			_, verr := ValidateInput([]InputField{f}, raw)
			goFits := verr == nil
			swiftTook := reflect.DeepEqual(c.Want[f.Key], v)
			if goFits != swiftTook {
				t.Errorf("%s: field %q value %#v: ValidateInput fits=%v (err %v), fixture takes it=%v",
					c.Name, f.Key, v, goFits, verr, swiftTook)
			}
			checked++
		}
	}
	if checked < 10 {
		t.Fatalf("only %d remembered values checked", checked)
	}
}
