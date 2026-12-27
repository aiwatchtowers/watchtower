package codesearch

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"slices"
	"sync"
	"testing"

	"watchtower/internal/codewalk"
)

// source yields rels, then err when it is not nil.
func source(err error, rels ...string) iter.Seq2[codewalk.File, error] {
	return func(yield func(codewalk.File, error) bool) {
		for _, rel := range rels {
			if !yield(codewalk.File{Rel: rel}, nil) {
				return
			}
		}
		if err != nil {
			yield(codewalk.File{}, err)
		}
	}
}

func TestRun_FilesAndRead(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.txt", "needle on disk\n")
	write(t, root, "not-given.txt", "needle\n")

	var mu sync.Mutex
	var asked []string
	got, sum := search(t, root, Options{
		Query: "needle",
		Files: source(nil, "a.txt", "sub/b.txt", "refused.txt"),
		Read: func(rel string) ([]byte, error) {
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, rel)
			if rel == "refused.txt" {
				return []byte("needle"), fs.ErrPermission
			}
			return fmt.Appendf(nil, "\nneedle of %s\n", rel), nil
		},
	})
	if want := []string{"a.txt:2:1", "sub/b.txt:2:1"}; !slices.Equal(positions(got), want) {
		t.Errorf("matches = %v, want %v", positions(got), want)
	}
	slices.Sort(asked)
	if want := []string{"a.txt", "refused.txt", "sub/b.txt"}; !slices.Equal(asked, want) {
		t.Errorf("Read was asked for %v, want %v", asked, want)
	}
	if sum.Files != 2 {
		t.Errorf("Files = %d, want 2: a file Read refuses is not searched", sum.Files)
	}

	// Files alone: read from the folder.
	got, _ = search(t, root, Options{Query: "needle", Files: source(nil, "a.txt")})
	if want := []string{"a.txt:1:1"}; !slices.Equal(positions(got), want) {
		t.Errorf("matches with Files alone = %v, want %v", positions(got), want)
	}
}

func TestRun_FilesErrorStops(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.txt", "needle\n")
	_, err := Run(context.Background(), root, Options{Query: "needle", Max: 10, Files: source(codewalk.ErrGit)},
		func(Match) error { return nil })
	if !errors.Is(err, codewalk.ErrGit) {
		t.Errorf("Run err = %v, want ErrGit", err)
	}
}
