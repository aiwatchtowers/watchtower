package automations

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// spliceCase is one row of testdata/splice_cases.json, shared with the
// Desktop's RecipeFrontmatterTests: a frontmatter block (fences included)
// and the `inputs:`/`artifacts:` text the Form-segment save must carry over.
type spliceCase struct {
	Name        string `json:"name"`
	Frontmatter string `json:"frontmatter"`
	Kept        string `json:"kept"`
}

// TestSpliceCases_KeptTextDecodesLikeTheDocument: for every shared splice
// case, the expected kept text alone decodes to the same `inputs` and
// `artifacts` values yaml.v3 reads from the whole frontmatter, and to no
// other key — so the Swift scanner's expected output is pinned to what Go's
// parser would see (#2683).
func TestSpliceCases_KeptTextDecodesLikeTheDocument(t *testing.T) {
	raw, err := os.ReadFile("testdata/splice_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []spliceCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no splice cases")
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			_, rest, ok := strings.Cut(tc.Frontmatter, "\n")
			end := strings.LastIndex(rest, "---")
			if !ok || end < 0 {
				t.Fatalf("frontmatter has no fences: %q", tc.Frontmatter)
			}
			var full, kept map[string]any
			if err := yaml.Unmarshal([]byte(rest[:end]), &full); err != nil {
				t.Fatalf("frontmatter does not parse: %v", err)
			}
			if err := yaml.Unmarshal([]byte(tc.Kept), &kept); err != nil {
				t.Fatalf("kept text does not parse: %v", err)
			}
			for key := range kept {
				if key != "inputs" && key != "artifacts" {
					t.Errorf("kept text holds %q", key)
				}
			}
			for _, key := range []string{"inputs", "artifacts"} {
				if !reflect.DeepEqual(full[key], kept[key]) {
					t.Errorf("%s: document %#v, kept %#v", key, full[key], kept[key])
				}
			}
		})
	}
}
