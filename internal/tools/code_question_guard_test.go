package tools

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestCodeQuestionGuard_NoGoToolReadsChatHistory is the Go half of the
// code-question guard (spec 2026-10-02 §9.4, owner decision 2): a
// `code_question` conversation must never surface outside its workbench's
// Questions tab. No model-facing Go tool — the registry here, the MCP
// server, the knowledge index — reads the chat tables, except the readers
// listed in chatTableReaders, so none can list or search those
// conversations. The same holds for a spec review thread
// (`spec_review_thread`, spec 2026-11-08 §3): it stays in its card. A new
// tool that reads the chat tables must keep both out (`context_type IS
// NULL`, or an allow-list without either) and extend this guard with
// behavioural tests before it is let through here: an entry in
// chatTableReaders naming those tests.
func TestCodeQuestionGuard_NoGoToolReadsChatHistory(t *testing.T) {
	seen := map[string]bool{}
	scans := [][]string{guardedSingleFiles}
	for _, dir := range []string{".", "../mcp", "../kb"} {
		files := guardedGoFiles(t, dir)
		if len(files) == 0 {
			t.Fatalf("no Go files in %s: the guard would pass vacuously", dir)
		}
		scans = append(scans, files)
	}
	for _, files := range scans {
		for _, file := range files {
			src, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			loc := chatTablesPattern.FindIndex(src)
			if loc == nil {
				continue
			}
			if reader, ok := chatTableReaders[file]; ok {
				seen[file] = true
				checkChatTableReader(t, file, src, reader)
				continue
			}
			t.Errorf("%s reads the chat tables (%q): code_question conversations must stay out of every chat history or search tool — filter them and extend this guard",
				file, src[loc[0]:loc[1]])
		}
	}
	for file := range chatTableReaders {
		if !seen[file] {
			t.Errorf("chatTableReaders lists %s, which no longer reads the chat tables: drop the entry", file)
		}
	}
}

// guardedSingleFiles are files scanned one by one outside the guarded
// directories: model-facing readers that live in a package with many other,
// non-model-facing chat-table readers (internal/db), which is not scanned
// whole. A missing file fails the guard (os.ReadFile).
var guardedSingleFiles = []string{
	// The consolidator's chat material (db.ListChatTurnsForIdeas): what it
	// returns becomes registry items an agent can see once approved.
	filepath.Join("..", "db", "chat_knowledge.go"),
}

// chatTableReader is a reviewed Go reader of the chat tables: its source
// filters `code_question`, `spec_review_thread` and `analytics_tuning`
// conversations out, and test, threadTest and tuningTest (funcs in testFile)
// prove it behaviourally.
type chatTableReader struct {
	testFile, test, threadTest, tuningTest string
}

// chatTableReaders are the Go files let through the guard, each with the
// behavioural test that proves code questions stay out.
var chatTableReaders = map[string]chatTableReader{
	// Kept chat artifacts in the knowledge index (chat knowledge, 2026-10-24).
	filepath.Join("..", "kb", "source_chat_artifact.go"): {
		testFile:   filepath.Join("..", "kb", "source_chat_artifact_test.go"),
		test:       "TestChatArtifactSource_SkipsCodeQuestionChats",
		threadTest: "TestChatArtifactSource_SkipsSpecReviewThreads",
		tuningTest: "TestChatArtifactSource_SkipsTuningChats",
	},
	// The chat's own history and artifacts (2026-11-16): the bound
	// conversation only, refused when it is an isolated thread.
	"chat_history.go": {
		testFile:   "chat_history_test.go",
		test:       "TestChatHistory_RefusesCodeQuestionChats",
		threadTest: "TestChatHistory_RefusesSpecReviewThreads",
		tuningTest: "TestChatHistory_RefusesTuningChats",
	},
	// The ideas consolidator's chat turns (chat knowledge, 2026-10-24).
	filepath.Join("..", "db", "chat_knowledge.go"): {
		testFile:   filepath.Join("..", "db", "chat_knowledge_test.go"),
		test:       "TestListChatTurnsForIdeas",
		threadTest: "TestListChatTurnsForIdeas_SkipsSpecReviewThreads",
		tuningTest: "TestListChatTurnsForIdeas_SkipsTuningChats",
	},
}

// checkChatTableReader: a listed reader still names the code_question,
// spec_review_thread, analytics_tuning and review_reviewer filters in its SQL, and its
// behavioural tests still exist.
func checkChatTableReader(t *testing.T, file string, src []byte, reader chatTableReader) {
	t.Helper()
	if !strings.Contains(string(src), "'code_question'") {
		t.Errorf("%s reads the chat tables but no longer filters 'code_question' conversations", file)
	}
	if !strings.Contains(string(src), "'spec_review_thread'") {
		t.Errorf("%s reads the chat tables but does not filter 'spec_review_thread' conversations", file)
	}
	if !strings.Contains(string(src), "'analytics_tuning'") {
		t.Errorf("%s reads the chat tables but does not filter 'analytics_tuning' conversations", file)
	}
	// The Inbox's Tune chat (inboxtune.ContextType, spec 2026-11-28 §4) is
	// isolated the same way as Analytics' tuning chat.
	if !strings.Contains(string(src), "'inbox_tuning'") {
		t.Errorf("%s reads the chat tables but does not filter 'inbox_tuning' conversations", file)
	}
	if !strings.Contains(string(src), "'owner_ask_explain'") {
		t.Errorf("%s reads the chat tables but does not filter 'owner_ask_explain' conversations", file)
	}
	if !strings.Contains(string(src), "'session_decision_discuss'") {
		t.Errorf("%s reads the chat tables but does not filter 'session_decision_discuss' conversations", file)
	}
	if !strings.Contains(string(src), "'watchman_goal'") {
		t.Errorf("%s reads the chat tables but does not filter 'watchman_goal' conversations", file)
	}
	if !strings.Contains(string(src), "'review_reviewer'") {
		t.Errorf("%s reads the chat tables but does not filter 'review_reviewer' conversations", file)
	}
	testSrc, err := os.ReadFile(reader.testFile)
	if err != nil {
		t.Errorf("%s: its behavioural test file: %v", file, err)
		return
	}
	for _, test := range []string{reader.test, reader.threadTest, reader.tuningTest} {
		if !strings.Contains(string(testSrc), "func "+test+"(t *testing.T)") {
			t.Errorf("%s: behavioural test %s is missing from %s", file, test, reader.testFile)
		}
	}
}

var chatTablesPattern = regexp.MustCompile(`\bchat_(conversations|messages|fts)\b`)

// guardedGoFiles lists the non-test Go files under dir, subpackages
// included (testdata and hidden directories skipped), so a tool moved into
// a subpackage stays under the guard.
func guardedGoFiles(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != dir && (entry.Name() == "testdata" || strings.HasPrefix(entry.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// TestCodeQuestionGuard_ScanRecursesIntoSubpackages: the guard's walk sees
// a nested package's files and leaves tests and testdata out.
func TestCodeQuestionGuard_ScanRecursesIntoSubpackages(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"top.go", "top_test.go", "sub/deeper/nested.go", "testdata/fixture.go", ".hidden/x.go"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("package x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := guardedGoFiles(t, root)
	want := []string{filepath.Join(root, "sub/deeper/nested.go"), filepath.Join(root, "top.go")}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("guardedGoFiles = %v, want %v", got, want)
	}
}
