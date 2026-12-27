package opencode

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"watchtower/internal/providers"
)

// The providers of the owner's global OpenCode config, for Watchtower's own AI
// calls: their definitions without their keys (owner decision, ask #3056).
// Which field may be copied is in providercopy.go. The owner's file is only
// ever read, and a project's file never.

// ownerProviders is what a call takes of the owner's config, and what it must
// not run with.
type ownerProviders struct {
	// docs are the copies, one for each of the owner's files and under its
	// name. A provider that is in both, or under both `provider` and
	// `providers`, stays so: OpenCode joins them by its own rules. Of one id
	// under both in one file only the native `providers` counts, a model that
	// only `provider` has is not offered; when both files have it under
	// `providers` the models add up and the key of opencode.jsonc is used (l1live
	// A7). `provider` in one file and `providers` in the other was not captured.
	docs []document
	// refused are the providers that are not copied, by canonicalProvider. A
	// provider refused in one place is copied from none, also when that place is a
	// left-over `provider` entry that OpenCode itself does not use.
	refused map[string]refusal
	// secrets are what may be keys in the variables that the copied definitions
	// name, for redaction. The child has the variables from its own environment;
	// nothing is added to it.
	secrets []string
}

// refusal is why a provider is not copied. The words are for the owner and
// have nothing of the definition but names that were checked (safeName).
type refusal struct {
	category providers.ErrorCategory
	name     string // "" when the id itself may not be shown
	why      string
}

func (r refusal) text() string {
	name := `The provider "` + r.name + `"`
	if r.name == "" {
		name = "A provider"
	}
	return name + " of your opencode.json is not used for Watchtower's own AI calls: " + r.why
}

func (r refusal) err() error { return failure(r.category, errors.New(r.text())) }

// providerSections are the config's keys for providers: OpenCode 1's, then the
// native one.
var providerSections = []string{"provider", "providers"}

// canonicalProvider is the id OpenCode 2 gives a provider of an OpenCode 1 id
// (opencode.ai/docs/migrate-v1).
func canonicalProvider(id string) string {
	switch id {
	case "azure-cognitive-services":
		return "azure"
	case "google-vertex-anthropic":
		return "google-vertex"
	}
	return id
}

// readOwnerProviders reads the owner's global config, for a call whose child
// starts from base. A file that cannot be read whole fails the call: it can
// define the very provider that the call would then reach in another way, with
// the prompt.
func readOwnerProviders(base []string) (ownerProviders, error) {
	dir := ownerConfigDir(nil)
	if dir == "" {
		return ownerProviders{}, nil
	}
	p := ownerProviders{refused: map[string]refusal{}}
	c := &copier{dir: dir, env: envOf(base)}
	for i, f := range readSnapshot(dir) {
		name, path, data, err := ownerConfigFiles[i], f.path, f.data, f.err
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return ownerProviders{}, configError(path, "could not be read: "+errClean(err).Error())
		}
		plain := stripJSONC(data)
		if len(bytes.TrimSpace(plain)) == 0 {
			continue // an empty file sets nothing
		}
		cfg, off := parseObject(plain)
		if off >= 0 {
			line, col := position(data, off)
			return ownerProviders{}, configError(path, fmt.Sprintf("is not valid JSON at line %d, column %d", line, col))
		}
		doc := document{name: name}
		for _, section := range providerSections {
			raw, ok := cfg.get(section)
			if !ok {
				continue
			}
			entries, off := parseObject(raw)
			if off >= 0 {
				return ownerProviders{}, configError(path, "has a list of providers in a form that Watchtower does not know")
			}
			var kept object
			for _, m := range entries {
				id := canonicalProvider(m.key)
				raw, why := c.provider(m.key, m.raw)
				if why != nil {
					if _, ok := p.refused[id]; !ok {
						p.refused[id] = *why
					}
					continue
				}
				kept = append(kept, member{m.key, raw})
			}
			doc.cfg = append(doc.cfg, member{section, kept.raw()})
		}
		p.docs = append(p.docs, doc)
	}
	p.dropRefused()
	slices.Sort(c.secrets)
	p.secrets = slices.Compact(c.secrets)
	return p, nil
}

// dropRefused takes a provider refused in one place out of the others, and
// what is empty then.
func (p *ownerProviders) dropRefused() {
	var docs []document
	for _, d := range p.docs {
		var cfg object
		for _, section := range d.cfg {
			entries, _ := parseObject(section.raw)
			entries = slices.DeleteFunc(entries, func(m member) bool {
				_, ok := p.refused[canonicalProvider(m.key)]
				return ok
			})
			if len(entries) > 0 {
				cfg = append(cfg, member{section.key, entries.raw()})
			}
		}
		if len(cfg) > 0 {
			docs = append(docs, document{d.name, cfg})
		}
	}
	p.docs = docs
}

// refusalOf is why a call for model ("provider/model") must not start.
func (p ownerProviders) refusalOf(model string) error {
	id, _, _ := strings.Cut(model, "/")
	if r, ok := p.refused[canonicalProvider(id)]; ok {
		return r.err()
	}
	return nil
}

// explain is err with the refused providers behind it, when err is that a
// sign-in or a model is missing: one of them can be why.
func (p ownerProviders) explain(err error) error {
	var f *providers.Failure
	if len(p.refused) == 0 || !errors.As(err, &f) || f.Category != providers.Auth && f.Category != providers.Model {
		return err
	}
	text := ""
	for _, id := range slices.Sorted(maps.Keys(p.refused)) {
		text += ". " + p.refused[id].text()
	}
	return failure(f.Category, fmt.Errorf("%w%s", f.Cause, text))
}

// configError is the failure of a call that did not start because of the
// owner's config file. Nothing of the file is in it.
func configError(path, why string) error {
	return failure(providers.Capability, fmt.Errorf("OpenCode did not run: %s %s", displayPath(path), why))
}

// envOf looks a variable up in env; the last of two counts, as for a child.
func envOf(env []string) func(string) string {
	vars := map[string]string{}
	for _, kv := range env {
		name, v, _ := strings.Cut(kv, "=")
		vars[name] = v
	}
	return func(name string) string { return vars[name] }
}

// readOwnerConfig is readOwnerFile; tests replace it.
var readOwnerConfig = readOwnerFile

// ownerText is one of the owner's files as it was read.
type ownerText struct {
	path string
	data []byte
	err  error
}

// readSnapshot reads the owner's files, one for each of ownerConfigFiles, as
// they were at one time: when one was replaced, written to, made or removed
// meanwhile, all are read again.
func readSnapshot(dir string) []ownerText {
	files := make([]ownerText, len(ownerConfigFiles))
	for i, name := range ownerConfigFiles {
		files[i].path = filepath.Join(dir, name)
	}
	changed := 0
	for range 3 {
		before := make([]os.FileInfo, len(files))
		for i, f := range files {
			before[i], _ = os.Stat(f.path) // nil: not there
		}
		for i := range files {
			files[i].data, files[i].err = readOwnerConfig(files[i].path)
		}
		changed = -1
		for i, f := range files {
			if after, _ := os.Stat(f.path); !sameVersion(before[i], after, f.err) {
				changed = i
			}
		}
		if changed < 0 {
			return files
		}
	}
	files[changed].err = errors.New("it changed while it was read")
	return files
}

// sameVersion reports that a file read with err was the same before and after;
// nil is a file that was not there.
func sameVersion(before, after os.FileInfo, err error) bool {
	if before == nil || after == nil {
		return before == nil && after == nil && err != nil
	}
	return os.SameFile(before, after) && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
}
