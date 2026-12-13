package hub

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// bgaiModelLeaves are the packages that call a model in-process. The hub's
// own internal/hub/transport is not one of them.
var bgaiModelLeaves = map[string]bool{
	"watchtower/internal/ai":                  true,
	"watchtower/internal/digest":              true,
	"watchtower/internal/agentloop":           true,
	"watchtower/internal/providers/transport": true,
	"watchtower/internal/claude":              true,
	"watchtower/internal/codex":               true,
}

// bgaiHarnessModules is the prefix of every harness module and its helpers
// (internal/harness/<id>, all, acpkit, conformance): a module runs its
// agent's CLI or calls a model, so the hub and the chat engine import none
// of them. The core internal/harness is the interface only and stays
// allowed.
const bgaiHarnessModules = "watchtower/internal/harness/"

// bgaiBanned reports whether import path p makes a model call in-process.
func bgaiBanned(p string) bool {
	return bgaiModelLeaves[p] || strings.HasPrefix(p, bgaiHarnessModules)
}

// BGAI-02, Decision 3 of #1886: the daemon hosts the hub and the chat engine
// in a background process, and no root context is marked owner. That is
// safe only while neither makes a model call in-process: every owner turn
// runs in a spawned `ai session` child with the owner's origin. An import of
// a model leaf here means an in-process call that the consent check would
// refuse while background AI is paused.
// A model call cmd hands in as a callback (the chat title hook) imports
// nothing here; TestBGAI02_HostedCallbacksNameTheirOrigin (internal/daemon)
// requires such a callback to mark its origin.
func TestBGAI02_HubAndChatEngineMakeNoInProcessModelCall(t *testing.T) {
	var offenders []string
	for _, root := range []string{".", filepath.Join("..", "chatengine")} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path != root && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imp := range f.Imports {
				p, _ := strconv.Unquote(imp.Path.Value)
				if bgaiBanned(p) {
					offenders = append(offenders, path+" imports "+p)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walking %s: %v", root, err)
		}
	}
	if len(offenders) > 0 {
		t.Fatalf("the hub or the chat engine now calls a model in-process:\n  %s\n"+
			"mark the serving request aiconsent.WithOwnerStarted at its handler and update this test",
			strings.Join(offenders, "\n  "))
	}
}

// Every package under internal/harness but the core is banned, the ones
// added after this test included; the core itself is not.
func TestBGAI02_HarnessModulesAreBanned(t *testing.T) {
	if bgaiBanned("watchtower/internal/harness") {
		t.Fatal("the harness core (interface only) is banned")
	}
	root := filepath.Join("..", "harness")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || path == root || !strings.HasSuffix(path, ".go") {
			return nil
		}
		dir := filepath.Dir(path)
		if dir == root {
			return nil
		}
		rel, err := filepath.Rel(root, dir)
		if err != nil {
			return err
		}
		if p := "watchtower/internal/harness/" + filepath.ToSlash(rel); !bgaiBanned(p) {
			t.Errorf("%s is not banned from the hub and the chat engine", p)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", root, err)
	}
	if !bgaiBanned("watchtower/internal/harness/all") {
		t.Fatal("internal/harness/all is not banned")
	}
}
