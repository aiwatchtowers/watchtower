package agy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/digest"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

var rootFlags = regexp.MustCompile(`^acp --gemini-dir (\.local/share/watchtower/\.agy-home/[0-9a-f]{16})/gemini --app-data-dir data --agent watchtower-text$`)

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	require.NoError(t, err)
	return info.Mode()
}

func TestAgyPrivateRoot(t *testing.T) {
	// ready is a home whose folder of private roots is there with the mode.
	ready := func(t *testing.T, perm os.FileMode) (home, base string) {
		t.Helper()
		home = t.TempDir()
		base = filepath.Join(home, privateHome)
		require.NoError(t, os.MkdirAll(base, 0o700))
		require.NoError(t, os.Chmod(base, perm))
		return home, base
	}
	made := func(t *testing.T, home string) *privateRoot {
		t.Helper()
		r, err := newPrivateRoot([]string{"HOME=" + home})
		require.NoError(t, err)
		return r
	}
	left := func(t *testing.T, base string) []string {
		t.Helper()
		entries, err := os.ReadDir(base)
		require.NoError(t, err)
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names
	}
	t.Run("made and removed", func(t *testing.T) {
		home := t.TempDir()
		r, err := newPrivateRoot([]string{"HOME=/nowhere", "HOME=" + home}) // the last one counts
		require.NoError(t, err)
		base := filepath.Join(home, privateHome)
		assert.Equal(t, base, filepath.Dir(r.path))
		assert.Regexp(t, rootFlags, "acp "+strings.Join(r.flags(), " "))
		assert.Equal(t, os.ModeDir|0o700, mode(t, r.path))
		assert.Equal(t, os.ModeDir|0o700, mode(t, base))
		r.remove()
		assert.Empty(t, left(t, base))
	})
	t.Run("a wrong mode is narrowed", func(t *testing.T) {
		home, base := ready(t, 0o755)
		defer made(t, home).remove()
		assert.Equal(t, os.ModeDir|0o700, mode(t, base))
	})
	t.Run("the sweep takes what nobody holds", func(t *testing.T) {
		home, base := ready(t, 0o700)
		outside := filepath.Join(home, "outside")
		require.NoError(t, os.Mkdir(outside, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(outside, "kept"), nil, 0o600))
		dead := filepath.Join(base, "dead", dataFolder)
		require.NoError(t, os.MkdirAll(dead, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dead, "conversation"), []byte("prompt"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(base, "file"), nil, 0o600))
		require.NoError(t, os.Symlink(outside, filepath.Join(base, "link")))
		require.NoError(t, os.Symlink(outside, filepath.Join(dead, "link")))
		live := made(t, home)
		defer live.remove()
		assert.Equal(t, []string{filepath.Base(live.path)}, left(t, base))
		second := made(t, home)
		assert.Len(t, left(t, base), 2, "a held one is not swept")
		second.remove()
		assert.Equal(t, []string{filepath.Base(live.path)}, left(t, base))
		assert.FileExists(t, filepath.Join(outside, "kept"), "a link is not followed")
	})
	t.Run("many at once", func(t *testing.T) {
		home := t.TempDir()
		start := make(chan struct{})
		errs := make([]error, 8)
		var all sync.WaitGroup
		for i := range errs {
			all.Go(func() {
				<-start
				for range 20 {
					r, err := newPrivateRoot([]string{"HOME=" + home})
					if err != nil {
						errs[i] = err
						return
					}
					err = os.WriteFile(filepath.Join(r.path, "x"), nil, 0o600)
					r.remove()
					if err != nil { // another one's sweep took a held root
						errs[i] = err
						return
					}
				}
			})
		}
		close(start)
		all.Wait()
		require.NoError(t, errors.Join(errs...))
		assert.Empty(t, left(t, filepath.Join(home, privateHome)))
	})
	t.Run("a link is not followed", func(t *testing.T) {
		home, base := ready(t, 0o700)
		theirs := filepath.Join(home, ".gemini")
		require.NoError(t, os.Mkdir(theirs, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(theirs, "kept"), nil, 0o600))
		require.NoError(t, os.Remove(base))
		require.NoError(t, os.Symlink(theirs, base))
		_, err := newPrivateRoot([]string{"HOME=" + home})
		require.Error(t, err)
		_, err = openBase(base) // the link put there after the first check
		require.Error(t, err)
		assert.Equal(t, os.ModeDir|0o755, mode(t, theirs), "the owner's folder is untouched")
		assert.Equal(t, []string{"kept"}, left(t, theirs))
	})
	// The owner's folder is where the sweep would find it.
	for name, owner := range map[string]string{
		"is the base":       privateHome,
		"lies in the base":  privateHome + "/theirs",
		"contains the base": ".local/share",
	} {
		t.Run("the owner's folder "+name, func(t *testing.T) {
			home, base := ready(t, 0o755)
			theirs := filepath.Join(home, owner)
			require.NoError(t, os.MkdirAll(theirs, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(theirs, "kept"), nil, 0o600))
			require.NoError(t, os.Symlink(theirs, filepath.Join(home, ".gemini")))
			_, err := newPrivateRoot([]string{"HOME=" + home})
			require.ErrorContains(t, err, "are not apart")
			assert.FileExists(t, filepath.Join(theirs, "kept"))
			assert.Equal(t, os.ModeDir|0o755, mode(t, base), "refused before anything is changed")
		})
	}
	t.Run("the owner's folder cannot be resolved", func(t *testing.T) {
		home, _ := ready(t, 0o700)
		require.NoError(t, os.Symlink(".gemini", filepath.Join(home, ".gemini")))
		_, err := newPrivateRoot([]string{"HOME=" + home})
		assert.Error(t, err)
	})
	t.Run("the sweep says what it could not open", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root opens every folder")
		}
		home, base := ready(t, 0o700)
		held := made(t, home)
		defer held.remove()
		var logged bytes.Buffer
		log.SetOutput(&logged)
		defer log.SetOutput(os.Stderr)
		made(t, home).remove()
		assert.Empty(t, logged.String(), "a held one is no failure")

		shut := filepath.Join(base, "a-shut")
		require.NoError(t, os.Mkdir(shut, 0o000))
		require.NoError(t, os.Mkdir(filepath.Join(base, "b-dead"), 0o700))
		made(t, home).remove()
		assert.Equal(t, 1, strings.Count(logged.String(), "permission denied"), logged.String())
		assert.NotContains(t, logged.String(), "a-shut")
		assert.ElementsMatch(t, []string{"a-shut", filepath.Base(held.path)}, left(t, base), "the sweep went on")
	})
	t.Run("another user's folder", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root owns the system's folder")
		}
		assert.ErrorContains(t, narrow("/usr"), "belongs to another user")
	})
	t.Run("no usable home", func(t *testing.T) {
		for _, env := range [][]string{nil, {"HOME="}, {"HOME=here"}} {
			_, err := newPrivateRoot(env)
			assert.Error(t, err)
		}
	})
}

// However a call ends, its root goes with it, and with it the prompts agy
// wrote there.
func TestAgyRootIsRemoved(t *testing.T) {
	shortGrace(t)
	check := func(t *testing.T, f *fakeAgy) {
		t.Helper()
		require.Len(t, f.roots(t), 1)
		assert.Empty(t, f.rootsLeft(t))
		f.assertGone(t)
	}
	for name, call := range callers {
		t.Run("answered "+name, func(t *testing.T) {
			f := newFakeAgy(t)
			require.NoError(t, call(t, f))
			check(t, f)
		})
		t.Run("no session "+name, func(t *testing.T) {
			f := newFakeAgy(t, signedOut)
			require.Error(t, call(t, f))
			check(t, f)
		})
	}
	for name, messages := range map[string][]string{
		"failed":  {fails(-32603, "no")},
		"crashed": {`{"do":"exit"}`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAgy(t)
			_, err := generateOn(t, f, play(messages...))
			require.Error(t, err)
			check(t, f)
		})
	}
	t.Run("the folder of the call cannot be made", func(t *testing.T) {
		f := newFakeAgy(t)
		r := NewGenerator("", "", f.cfg).request(ctxFor(t), "", "hi")
		r.workDir = filepath.Join(f.home, "missing")
		_, err := open(ctxFor(t), r)
		require.Error(t, err)
		assert.Empty(t, f.launches(t))
		assert.Empty(t, f.rootsLeft(t))
	})
	t.Run("cancelled and killed", func(t *testing.T) {
		f := newFakeAgy(t)
		ctx, cancel := context.WithCancel(ctxFor(t))
		defer cancel()
		err := after(t, f, ctx, `{"do":"hang"}`, func() {
			assert.Equal(t, f.roots(t), f.rootsLeft(t), "it is there while agy runs")
			cancel()
		})
		assert.Equal(t, providers.Cancelled, failureOf(t, err).Category)
		check(t, f)
	})
}

// A chat's root lives as long as its process, whatever other calls sweep.
func TestAgyChatKeepsItsRoot(t *testing.T) {
	f := newFakeAgy(t)
	one, two := chat(t, f), chat(t, f)
	first := ask(t, one, "one", "")
	require.NoError(t, first.err)
	require.NoError(t, ask(t, two, "one", "").err)
	_, err := generateOn(t, f, "batch")
	require.NoError(t, err)
	roots := f.roots(t)
	require.Len(t, roots, 3)
	assert.ElementsMatch(t, roots[:2], f.rootsLeft(t))
	require.NoError(t, ask(t, one, "two", first.id).err)
	require.NoError(t, one.Close())
	assert.Equal(t, roots[1:2], f.rootsLeft(t))
	require.NoError(t, two.Close())
	assert.Empty(t, f.rootsLeft(t))
}

// A root that stays does not cost the answer; the next call's sweep takes it.
func TestAgyFailedRemoval(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes files from a folder of any mode")
	}
	f := newFakeAgy(t, locksFiles)
	text, err := generateOn(t, f, "hi")
	locked := filepath.Join(f.home, f.roots(t)[0], geminiFolder, dataFolder, "conversations")
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	require.NoError(t, err)
	assert.Equal(t, "Hello", text)
	require.Equal(t, f.roots(t), f.rootsLeft(t))

	require.NoError(t, os.Chmod(locked, 0o700))
	require.NoError(t, os.Remove(filepath.Join(f.dir, locksFiles)))
	_, err = generateOn(t, f, "hi")
	require.NoError(t, err)
	assert.Empty(t, f.rootsLeft(t))
}

// envHoldRoot makes this test binary a Watchtower that dies in a call.
const envHoldRoot = "WT_TEST_HOLD_AGY_ROOT"

func TestAgySweepsAfterAKilledHost(t *testing.T) {
	if os.Getenv(envHoldRoot) != "" {
		r, err := newPrivateRoot(os.Environ())
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(r.path, "conversation"), []byte("prompt"), 0o600))
		_, _ = os.Stdout.WriteString(filepath.Base(r.path) + "\n")
		_, _ = os.Stdin.Read(make([]byte, 1)) // until killed, or the parent is gone
		return
	}
	f := newFakeAgy(t)
	host := exec.Command(os.Args[0], "-test.run=^TestAgySweepsAfterAKilledHost$")
	host.Env = append(os.Environ(), envHoldRoot+"=1")
	stdin, err := host.StdinPipe()
	require.NoError(t, err)
	defer func() { _ = stdin.Close() }()
	stdout, err := host.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, host.Start())
	kill := func() { _ = host.Process.Kill(); _ = host.Wait() }
	t.Cleanup(kill)
	line, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err)
	theirs := privateHome + "/" + strings.TrimSpace(line)

	_, err = generateOn(t, f, "hi")
	require.NoError(t, err)
	assert.Equal(t, []string{theirs}, f.rootsLeft(t), "a live host's root stays")
	kill()
	_, err = generateOn(t, f, "hi")
	require.NoError(t, err)
	assert.Empty(t, f.rootsLeft(t))
}

// callers are the two kinds of call; each runs one on f.
var callers = map[string]func(t *testing.T, f *fakeAgy) error{
	"batch": func(t *testing.T, f *fakeAgy) error {
		_, _, _, err := NewGenerator("", "", f.cfg).Generate(ctxFor(t), "system", "user", "")
		return err
	},
	"chat": func(t *testing.T, f *fakeAgy) error {
		_, _, err := NewClient("", "x.db", f.cfg).QuerySync(ctxFor(t), "system", "user", "")
		return err
	},
}

// swap sets one of the package's test seams for the test.
func swap[T any](t *testing.T, seam *T, value T) {
	t.Helper()
	was := *seam
	*seam = value
	t.Cleanup(func() { *seam = was })
}

// The two files of a root, for a call with our server and for any other.
const (
	askSettings  = `{"permissions":{"ask":["read_file(*)"],"deny":["write_file(*)","command(*)","read_url(*)","execute_url(*)"]}}`
	denySettings = `{"permissions":{"deny":["read_file(*)","write_file(*)","command(*)","read_url(*)","execute_url(*)"]}}`
	agentHead    = "---\nname: watchtower-text\ndescription: Answers in text\nmainAgent: true\nsubagent: false\n"
	serverAgent  = agentHead + "excludeDefaultComponents: false\ntools: [read_file]\n---\nYou answer the user in text.\n"
	noToolAgent  = agentHead + "excludeDefaultComponents: true\ntools: []\n---\nYou answer the user in text.\n"
)

// agents are the agent files the starts found.
func (f *fakeAgy) agents(t *testing.T) []string {
	t.Helper()
	var texts []string
	for _, line := range f.lines(t, "agent") {
		text, err := strconv.Unquote(line)
		require.NoError(t, err)
		texts = append(texts, text)
	}
	return texts
}

// Every agy finds the rules in the data folder it uses, and its agent. With our
// server the rules ask about a read and the agent names read_file; any other
// call has reads denied and an agent that names no tool.
func TestAgyReadRules(t *testing.T) {
	const ask, deny = askSettings, denySettings
	agentFor := map[string]string{ask: serverAgent, deny: noToolAgent}
	for name, want := range map[string]string{"chat": ask, "batch": deny} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAgy(t)
			require.NoError(t, callers[name](t, f))
			require.NoError(t, callers[name](t, f), "a new process gets them anew")
			assert.Equal(t, []string{want, want}, f.lines(t, "settings"))
			assert.Equal(t, []string{agentFor[want], agentFor[want]}, f.agents(t))
		})
	}
	for name, mute := range map[string]func(*Client){
		"chat without servers":    (*Client).SetNoMCPServers,
		"chat without a database": func(c *Client) { c.dbPath = "" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAgy(t)
			c := NewClient("", "x.db", f.cfg)
			mute(c)
			_, _, err := c.QuerySync(ctxFor(t), "", "hi", "")
			require.NoError(t, err)
			assert.Equal(t, []string{deny}, f.lines(t, "settings"))
			assert.Equal(t, []string{noToolAgent}, f.agents(t))
		})
	}
	t.Run("image", func(t *testing.T) {
		f := newFakeAgy(t)
		image := filepath.Join(t.TempDir(), "x.png")
		require.NoError(t, os.WriteFile(image, []byte("\x89PNG\r\n\x1a\n"), 0o600))
		ctx := digest.WithWorkDir(ctxFor(t), filepath.Join(t.TempDir(), "work"))
		_, _, err := NewGenerator("", "", f.cfg).GenerateWithImage(ctx, "", "hi", image, "")
		require.NoError(t, err)
		assert.Equal(t, []string{deny}, f.lines(t, "settings"))
		assert.Equal(t, []string{noToolAgent}, f.agents(t))
	})
	t.Run("private", func(t *testing.T) {
		r, err := newPrivateRoot([]string{"HOME=" + t.TempDir()})
		require.NoError(t, err)
		defer r.remove()
		require.NoError(t, r.writeConfig(true))
		data := filepath.Join(r.path, geminiFolder, dataFolder)
		assert.Equal(t, os.ModeDir|0o700, mode(t, filepath.Dir(data)))
		assert.Equal(t, os.ModeDir|0o700, mode(t, data))
		assert.Equal(t, os.FileMode(0o600), mode(t, filepath.Join(data, settingsFile)))
		agents := filepath.Join(r.path, "gemini", "config", "agents")
		assert.Equal(t, os.ModeDir|0o700, mode(t, filepath.Dir(agents)))
		assert.Equal(t, os.ModeDir|0o700, mode(t, agents))
		assert.Equal(t, os.FileMode(0o600), mode(t, filepath.Join(agents, "watchtower-text.md")))
		assert.Error(t, r.writeConfig(true), "written once")
	})
}

// No call runs on the owner's normal root, chat or background: without the
// private one it fails, typed, and is not tried again.
func TestAgyIsolatedRootRequired(t *testing.T) {
	for name, call := range callers {
		t.Run(name, func(t *testing.T) {
			t.Run("used", func(t *testing.T) {
				f := newFakeAgy(t)
				require.NoError(t, call(t, f))
				assert.Len(t, f.roots(t), 1)
				assert.NoDirExists(t, filepath.Join(f.home, ".gemini"))
			})
			t.Run("cannot be made", func(t *testing.T) {
				f := newFakeAgy(t)
				theirs := filepath.Join(f.home, ".gemini")
				require.NoError(t, os.Mkdir(theirs, 0o700))
				root := filepath.Join(f.home, privateHome)
				require.NoError(t, os.MkdirAll(filepath.Dir(root), 0o700))
				require.NoError(t, os.Symlink(theirs, root))
				err := call(t, f)
				assert.Equal(t, providers.Capability, failureOf(t, err).Category)
				require.ErrorIs(t, err, ErrIsolationUnavailable)
				assert.ErrorIs(t, err, digest.ErrAICall)
				assert.NotContains(t, err.Error(), f.home)
				assert.Empty(t, f.launches(t))
			})
			t.Run("not apart from the owner's", func(t *testing.T) {
				f := newFakeAgy(t)
				theirs := filepath.Join(f.home, privateHome, "theirs")
				require.NoError(t, os.MkdirAll(theirs, 0o700))
				require.NoError(t, os.Symlink(theirs, filepath.Join(f.home, ".gemini")))
				err := call(t, f)
				assert.Equal(t, providers.Capability, failureOf(t, err).Category)
				require.ErrorIs(t, err, ErrIsolationUnavailable)
				assert.NotContains(t, err.Error(), f.home)
				assert.Empty(t, f.launches(t))
				assert.DirExists(t, theirs)
			})
			for what, fault := range map[string]func(t *testing.T){
				"a link in the folder's place": func(t *testing.T) {
					swap(t, &rootMade, func(r *privateRoot) {
						require.NoError(t, os.Symlink(os.Getenv("HOME"), filepath.Join(r.path, geminiFolder)))
					})
				},
				"the root is gone": func(t *testing.T) {
					swap(t, &rootMade, func(r *privateRoot) { require.NoError(t, os.Remove(r.path)) })
				},
				"a file in the settings' place": func(t *testing.T) {
					swap(t, &foldersMade, func(r *privateRoot) {
						require.NoError(t, os.WriteFile(filepath.Join(r.path, geminiFolder, dataFolder, settingsFile), []byte("{}"), 0o600))
					})
				},
				// Inside the root: a link out of it is refused by os.Root alone.
				"a link in the settings' place": func(t *testing.T) {
					swap(t, &foldersMade, func(r *privateRoot) {
						require.NoError(t, os.Symlink("other.json", filepath.Join(r.path, geminiFolder, dataFolder, settingsFile)))
					})
				},
				"a full disk at the settings":   func(t *testing.T) { fullDisk(t, settingsFile) },
				"a full disk at the agent file": func(t *testing.T) { fullDisk(t, agentFile) },
				"a file in the agent file's place": func(t *testing.T) {
					swap(t, &foldersMade, func(r *privateRoot) {
						require.NoError(t, os.WriteFile(filepath.Join(r.path, geminiFolder, configFolder, agentsFolder, agentFile), []byte(noToolAgent), 0o600))
					})
				},
				"a link in the agent file's place": func(t *testing.T) {
					swap(t, &foldersMade, func(r *privateRoot) {
						require.NoError(t, os.Symlink("other.md", filepath.Join(r.path, geminiFolder, configFolder, agentsFolder, agentFile)))
					})
				},
				"the agent file's folder is gone": func(t *testing.T) {
					swap(t, &foldersMade, func(r *privateRoot) {
						require.NoError(t, os.Remove(filepath.Join(r.path, geminiFolder, configFolder, agentsFolder)))
					})
				},
			} {
				t.Run("the root's files cannot be written: "+what, func(t *testing.T) {
					f := newFakeAgy(t)
					fault(t)
					err := call(t, f)
					assert.Equal(t, providers.Capability, failureOf(t, err).Category)
					require.ErrorIs(t, err, ErrIsolationUnavailable)
					assert.NotContains(t, err.Error(), f.home)
					assert.Empty(t, f.launches(t))
					assert.Empty(t, f.rootsLeft(t))
					assert.NoDirExists(t, filepath.Join(f.home, dataFolder))
				})
			}
			t.Run("refused by agy", func(t *testing.T) {
				f := newFakeAgy(t, refusesRoot)
				err := call(t, f)
				assert.Equal(t, providers.Transport, failureOf(t, err).Category)
				require.ErrorIs(t, err, ErrTransportCrashed)
				assert.Contains(t, logredact.Full(err), "must not be absolute", "the owner sees why")
				assert.NotContains(t, err.Error(), "must not be absolute")
				assert.Len(t, f.roots(t), 1, "one start, on the private root")
				assert.Empty(t, f.rootsLeft(t))
			})
		})
	}
}

// fullDisk makes the write of the root's file of that name stop half-way.
func fullDisk(t *testing.T, name string) {
	t.Helper()
	whole := writeFile
	swap(t, &writeFile, func(f *os.File, text string) (int, error) {
		if filepath.Base(f.Name()) != name {
			return whole(f, text)
		}
		n, _ := f.WriteString(text[:5])
		return n, &os.PathError{Op: "write", Path: filepath.Join(os.Getenv("HOME"), f.Name()), Err: syscall.ENOSPC}
	})
}

// The words for a Mac where agy cannot be kept apart.
func TestAgyBackgroundRoleRefusedWithoutIsolation(t *testing.T) {
	f := newFakeAgy(t)
	t.Setenv("HOME", "")
	err := callers["batch"](t, f)
	assert.Equal(t, providers.Capability, failureOf(t, err).Category)
	assert.Contains(t, err.Error(), "Antigravity can't run background tasks on this Mac")
	assert.Contains(t, callers["chat"](t, f).Error(), "Antigravity can't run on this Mac")
	assert.Empty(t, f.launches(t))
}
