package watchman

import (
	"math"
	"math/rand/v2"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunsProgram(t *testing.T) {
	programs := []string{"apply_patch", "--run-as-patch"}
	for _, command := range []string{
		"apply_patch",
		"apply_patch '*** Begin Patch\n*** End Patch'",
		"apply_patch <<EOF\n*** Begin Patch\n$X\n*** End Patch\nEOF",
		"apply_patch <<-'EOF'\n\t*** Begin Patch\n\t*** End Patch\n\tEOF",
		"apply_patch < p.diff",
		"apply_patch \"$(cat p.diff)\"",
		"< p.diff apply_patch",
		"2>/dev/null apply_patch p",
		"cat p.diff | apply_patch",
		"git status && apply_patch p",
		"git status; apply_patch p",
		"git status\napply_patch p",
		"make & apply_patch p",
		`bash -c "apply_patch p"`,
		`bash -lc 'cd x && apply_patch p'`,
		"sudo apply_patch p",
		"env X=1 apply_patch p",
		"X=1 apply_patch p",
		"timeout 5 apply_patch p",
		"ls | xargs apply_patch",
		"find . -exec apply_patch {} ;",
		"/usr/local/bin/apply_patch p",
		`"apply_patch" p`,
		`apply\_patch p`,
		`ap'ply_pa'tch p`,
		"(apply_patch p)",
		"(cd x && apply_patch p)",
		"{ apply_patch p; }",
		"$(apply_patch p)",
		"echo $(apply_patch p)",
		"echo \"$(apply_patch p)\"",
		"echo `apply_patch p`",
		"x=$(apply_patch p)",
		"diff <(apply_patch p) x",
		"if true; then apply_patch p; fi",
		"for f in *; do apply_patch $f; done",
		"while ! apply_patch p; do ls; done",
		"! apply_patch p",
		"tee >(apply_patch) < p",
		"case x in x) apply_patch p;; esac",
		"case x in y) ls;; x) apply_patch p;; esac",
		"coproc apply_patch p",
		"p=apply_patch; $p x",
		"eval apply_patch p",
		"source <(apply_patch p)",
		"echo 'apply_patch p' | sh",
		"sh <<'EOF'\napply_patch p\nEOF",
		"cat <<'EOF' | sh\napply_patch p\nEOF",
		"cat > a <<'EOF'\ntext\nEOF\napply_patch p",
		"cat > a <<EOF\n$(apply_patch p)\nEOF",
		"git commit -m \"$(cat <<EOF\n$(apply_patch p)\nEOF\n)\"",
		`cd "$X" && apply_patch p`,
		"agent --run-as-patch p",
		"f() { apply_patch p; }; f",
		"apply_patch 'unclosed",
		// Not told from a run: refused.
		"python3 - <<'EOF'\napply_patch = 1\nEOF",
		"grep $(cat x) apply_patch",
		"echo apply_patch; $_ p",
		"echo 'apply_patch p' > a.sh; sh a.sh",
		"echo 'apply_patch p' | tee a.sh; sh a.sh",
		"cat > a.sh <<'EOF'\napply_patch p\nEOF\nsh a.sh",
		"cat > Makefile <<'EOF'\na:\n\tapply_patch p\nEOF\nmake a",
		"n=$(rg -o apply_patch a); $n p",
		"test -v 'a[$(apply_patch p)]'",
		"exec > a.sh; echo apply_patch p; sh a.sh",
		"if true; then echo 'apply_patch p'; fi | sh",
		"for i in 1; do\necho 'apply_patch p'\ndone | sh",
		"{\necho 'apply_patch p'\n} > a.sh\nsh a.sh",
		"(\necho 'apply_patch p'\n) | sh",
		"$(rg -o apply_patch a) p",
		"rg -o apply_patch a | xargs -I{} {} p",
		"rg --pre apply_patch x .",
		"git grep -Oapply_patch x",
		"go test -exec apply_patch ./x",
		"find . -execdir apply_patch {} +",
		"awk '{system(\"apply_patch p\")}' a",
		"apply_{patch,} p",
		"{apply_patch,p}",
		"echo ${x:-'}; rg ' ; apply_patch p '",
		// The name with an expansion in it that may be empty.
		`apply"$x"_patch p`, "apply_$()patch p", "apply_``patch p", "apply${x:-${y}}_patch p", "apply$''_patch p", `apply$""_patch p`, "apply${x+{}_patch p",
		// Mentions, but beside or in a command that is not on the table.
		"rg apply_patch . > out.txt; head out.txt",
		"rg apply_patch . # don't stop",
		`rg x\|apply_patch .`,
		"git commit -m \"$(cat <<'EOF'\nRead a patch\n\napply_patch names its files\nEOF\n)\"",
		"command -v apply_patch",
		"which apply_patch",
		"for f in $(rg -l apply_patch .); do wc -l $f; done",
		"n=$(grep -c apply_patch a); echo $n",
		"if grep -q apply_patch a; then ls; fi",
		"source x/activate && rg apply_patch .",
		"bash x.sh && rg apply_patch .",
		"$BIN/lint run; grep apply_patch a",
		"timeout 60 go test -run apply_patch ./x",
		"GOFLAGS=-trimpath go test -run apply_patch ./x",
		"go test ./x -run apply_patch | tee log",
		"bash -lc 'rg -n apply_patch . | head'",
		"rg -l apply_patch . | sort | uniq -c",
		"[ -f apply_patch ] && ls",
		"awk '/apply_patch/' a",
		"sed -n '/apply_patch/p' a",
		"find . -name apply_patch",
		"git -C x log --grep apply_patch",
		"git push origin apply_patch",
		"rm -f x/apply_patch",
		"cat > notes.md <<'EOF'\nrun `x`; apply_patch\nEOF\ngit add notes.md",
	} {
		assert.True(t, RunsProgram(command, programs), command)
	}
	for _, command := range []string{
		"",
		"ls",
		"apply_patches p",
		"rg --run-as-patches .; sh x.rs",
		"sh apply_patch.sh",
		"rg apply_patch internal",
		"rg 'apply_patch|applypatch' .",
		"rg -n \"apply_patch <<\" .",
		"rg '(apply_patch)' .",
		"rg 'apply_patch$' .",
		"grep -rn 'x; apply_patch y' .",
		"echo x > apply_patch",
		"echo 'run (apply_patch)' > notes.txt",
		`git commit -m "apply_patch: read its files"`,
		"git commit -am 'apply_patch' --no-verify",
		"ls x/apply_patch",
		"go test ./x -run apply_patch",
		"cat > notes.md <<EOF\napply_patch writes files\nEOF",
		"git log --grep=apply_patch | head -5",
	} {
		assert.False(t, RunsProgram(command, programs), command)
	}
}

// The guard has a few seconds for a call, and an agent writes its length: a
// text of any shape is read in one pass, under maxCommandBytes by every reader
// and past it, where the text is still read for the names.
func TestRunsProgramLongText(t *testing.T) {
	programs := []string{"apply_patch", "applypatch"}
	for _, unit := range []string{"|cat", ";ls 'a'", "{a,b}", "{a,", "$(", "echo $?;", "<<A\n", "cat <<'A'\nA\n", "'", "`", "> a ", " apply_patch", "\\\n"} {
		text := func(size int) string { return "rg apply_patch ." + strings.Repeat(unit, size/len(unit)) }

		short, long := text(60_000/8), text(60_000)
		require.LessOrEqual(t, len(long), maxCommandBytes)
		assertLinearRead(t, unit, programs, short, long, 8, 3)

		short, long = text(500_000/7), text(500_000)
		require.Greater(t, len(short), maxCommandBytes)
		assert.True(t, assertLinearRead(t, unit, programs, short, long, 7, 1), unit)
		assert.False(t, RunsProgram("apply_patch p;"+strings.Repeat(unit, 500_000/len(unit)), nil), unit)
	}
}

// assertLinearRead fails unless RunsProgram reads long in linear time, and
// returns what it says of long. Linear is measured as scaling, not as a
// wall-clock bound: the CPU time of one call on long against that of growth
// calls on short, a text growth times shorter, so the same bytes in all.
// Linear work costs about the same both ways, quadratic work growth times
// more for long. Each side keeps its cheapest of interleaved samples, at
// least minSamples and more while the ratio looks too high: up to
// maxSamples, fewer when it is far too high to be noise.
func assertLinearRead(t *testing.T, unit string, programs []string, short, long string, growth, minSamples int) (runs bool) {
	t.Helper()
	const (
		maxRatio               = 3
		farRatio               = 2 * maxRatio
		farSamples, maxSamples = 3, 7
	)
	bestShort, bestLong := time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)
	for n := 1; n <= maxSamples; n++ {
		bestShort = min(bestShort, cpuTime(t, func() {
			for range growth {
				RunsProgram(short, programs)
			}
		}))
		bestLong = min(bestLong, cpuTime(t, func() { runs = RunsProgram(long, programs) }))
		if n >= minSamples && bestLong <= maxRatio*bestShort || n >= farSamples && bestLong > farRatio*bestShort {
			break
		}
	}
	t.Logf("%q: %d bytes %v, %d texts of 1/%d of them %v", unit, len(long), bestLong, growth, growth, bestShort)
	if bestLong > maxRatio*bestShort {
		t.Fatalf("%q: %d bytes took %v of CPU, %d texts of 1/%d of them %v: not linear", unit, len(long), bestLong, growth, growth, bestShort)
	}
	return runs
}

// cpuTime is the user plus system CPU time the process spends running f. It
// leaves out the waits for a core, which the wall clock counts, but can still
// rise with load: compare best samples by their ratio, not with a bound.
func cpuTime(t *testing.T, f func()) time.Duration {
	t.Helper()
	used := func() time.Duration {
		var ru syscall.Rusage
		require.NoError(t, syscall.Getrusage(syscall.RUSAGE_SELF, &ru))
		return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
	}
	runtime.GC() // a collection owed by an earlier run is not f's
	before := used()
	f()
	return used() - before
}

// One form of each kind that the plain syntax does not have, outside quotes
// and, where the shell reads it there too, in them.
func TestRunsProgram_PlainSyntaxOnly(t *testing.T) {
	programs := []string{"apply_patch"}
	refused := []string{
		// A backslash, a comment, an expansion, a glob, a job, a group.
		`rg apply_patch \x`, "rg apply_patch \\\nx", "rg apply_patch # x", "rg apply_patch $x", "rg apply_patch ${x}", "rg apply_patch $(x)", "rg apply_patch `x`",
		"rg apply_patch $'x'", `rg apply_patch $"x"`, "rg apply_patch $?", "echo apply_patch $?[1]", "echo apply_patch $?x", "echo apply_patch $$",
		"rg apply_patch *", "rg apply_patch ?", "rg apply_patch [a]", "rg apply_patch <->", "rg apply_patch ^a", "rg apply_patch ~", "rg apply_patch {a,b}", "rg apply_patch !a",
		"rg apply_patch &", "rg apply_patch & ls", "rg apply_patch |& cat", "rg apply_patch &&& ls", "rg apply_patch &| ls", "(rg apply_patch)", "{ rg apply_patch; }",
		"rg apply_patch =x", "rg apply_patch ''=x", "rg apply_patch \v x", "rg apply_patch \f", "rg apply_patch \u00a0", "rg apply_patch \u00e9", "rg apply_patch \x01", "rg apply_patch\r\nls",
		// In quotes.
		`echo "apply_patch $x"`, `echo "apply_patch $(x)"`, "echo \"apply_patch `x`\"", "echo \"apply_patch \\\nx\"", `echo "apply_patch $?[1]"`, `echo "apply_patch $?:h"`,
		`rg "apply_patch $?"`, "rg 'apply_patch \x00'", "rg 'apply_patch \r'", `rg "apply_patch \"`, "rg 'apply_patch", `rg "apply_patch`,
		// Redirects.
		"echo apply_patch >| a", "echo apply_patch &> a", "echo apply_patch &>> a", "echo apply_patch >& a", "echo apply_patch >&1", "echo apply_patch 2>&-", "echo apply_patch 2>&1x",
		"echo apply_patch 1> a", "echo apply_patch 3> a", "echo apply_patch 12> a", "echo apply_patch a> b", "echo apply_patch >>> a", "echo apply_patch >! a", "echo apply_patch > 'a'",
		"echo apply_patch > $a", "echo apply_patch > =a", "echo apply_patch > a:b", "echo apply_patch >\\\n a", "echo apply_patch >", "echo apply_patch >\na", "echo apply_patch >(cat)",
		"rg apply_patch < a", "rg apply_patch <> a", "rg apply_patch <(ls)", "rg apply_patch <&3", "> apply_patch", "echo apply_patch >.git/config",
		// Heredocs.
		"cat <<< apply_patch", "cat <<'A' <<'B'\napply_patch\nA\nB", "cat <<'A'\nA\ncat <<'B'\napply_patch\nB", "cat <<-'A'\napply_patch\nA", "cat <<\\A\napply_patch\nA", "cat <<'A'B\napply_patch\nAB",
		"cat <<'A-B'\napply_patch\nA-B", "cat 0<<'A'\napply_patch\nA", "cat <<'A'\napply_patch", "cat <<'A'\napply_patch\nA ", "cat <<'A' 'x\ny'\napply_patch\nA", "cat apply_patch <<'A'",
		"cat <<A\napply_patch $x\nA", "cat <<A\napply_patch `x`\nA", "cat <<A\napply_patch \\\nA\nA", "<<'A'\napply_patch\nA",
		"cat <<A\nx\\\nA\necho '\nA\napply_patch p\necho '", "cat <<A'B'\nx\nA\necho '\nAB\napply_patch p\necho '",
		// A redirect with no command.
		"2>&1\nrg apply_patch", ">&2\nrg apply_patch", "rg apply_patch\n2>&1", "rg apply_patch |\n2>&1\nhead", "rg apply_patch | 2>&1", "rg apply_patch; >&2; ls",
		// The git folder, and an option that writes a file.
		"cd .git && git log --grep=apply_patch", "cd .git/hooks && rg apply_patch .", "cd x/.GIT; rg apply_patch .",
		"go test ./x -run apply_patch -coverprofile=a.sh", "go test ./x -run apply_patch --coverprofile a.sh",
		"cargo test apply_patch --target-dir a", "cargo test apply_patch -- --logfile a", "git log --grep=apply_patch --output=a", "git diff --output a apply_patch",
		// Commands that are not whole.
		"; rg apply_patch", "rg apply_patch ;; ls", "rg apply_patch |", "rg apply_patch &&\n", "rg apply_patch\n| cat", "rg apply_patch ||| ls",
	}
	for _, command := range refused {
		assert.True(t, RunsProgram(command, programs), "%q", command)
	}
	for _, command := range []string{
		`rg 'apply_patch \$x $(x) *?[a]{b,c}#&;|<>~!^=é'`, `rg "apply_patch \$x \(x\) *?[a]{b,c}#&;|<>~!^=é"`, "rg 'apply_patch\nx'",
		`echo apply_patch $?`, `echo apply_patch "$?" "a=$? b"; ls`, "rg apply_patch a=b ./a-b_c/@x:1,2%+3",
		"echo apply_patch >a", "echo apply_patch >> a", "echo apply_patch 2>a", "echo apply_patch 2>>\ta", "echo apply_patch >&2", "echo apply_patch >a 2>&1", ">a echo apply_patch",
		"cat <<'A'\napply_patch $(x) `x` \\\nA", "cat <<\"A\" | head -1 && ls\n\nA\nrg apply_patch", "cat <<A\napply_patch 'x\nA\n",
		"\n\nrg apply_patch |\n\nhead;\n\nls\n",
	} {
		assert.False(t, RunsProgram(command, programs), "%q", command)
	}
}

// Whatever surrounds the name, a call that passes has it in quotes, in a
// heredoc's text, or as an argument of a command of the table.
func TestRunsProgram_NameIsOnlyText(t *testing.T) {
	pieces := []string{
		" ", " ", " ", "\n", "\t", "'", "'", `"`, `"`, `\`, "$", "$?", "`", "<", "<<", "<<'A'", "<<A", "\nA\n", ">", ">>", "2>&1", "&", "&&", "|", "||", ";", "(", ")", "{", "}", "[", "]",
		"#", "=", "~", "*", "?", "!", "^", "\r", "\v", "\u00a0", "1", "-", "x", "rg ", "echo ", "cat ", "git grep ", "apply_patch p",
	}
	doc := regexp.MustCompile(`(?s)<<(?:'A'|A)([^\n]*)\n(?:.*?\n)??A(?:\n|$)`)
	quoted := regexp.MustCompile(`(?s)'[^']*'|"(?:[^"\\]|\\.)*"`)
	argument := regexp.MustCompile(`^\s*(?:>>?\s*\w+\s+)*(?:rg|echo|cat|grep|git grep)\s`)
	random := rand.New(rand.NewPCG(3781, 3))
	passed := 0
	for range 150_000 {
		var b strings.Builder
		b.WriteString([]string{"", "echo x", "rg x ", "cat "}[random.IntN(4)])
		at := random.IntN(6)
		for i := range 6 {
			if i == at {
				b.WriteString("apply_patch p")
			}
			b.WriteString(pieces[random.IntN(len(pieces))])
		}
		command := b.String()
		if RunsProgram(command, []string{"apply_patch"}) {
			continue
		}
		passed++
		// Quotes first: a heredoc of these calls has none before its body but
		// its own, and one in the body is text.
		bare := quoted.ReplaceAllString(doc.ReplaceAllString(command, "$1\n"), "Q")
		for _, part := range strings.FieldsFunc(strings.ReplaceAll(bare, "2>&1", " "), func(r rune) bool { return strings.ContainsRune(";|&\n", r) }) {
			if before, _, named := strings.Cut(part, "apply_patch"); named && !argument.MatchString(before) {
				t.Fatalf("%q passes, and %q starts with the name", command, part)
			}
		}
	}
	assert.Greater(t, passed, 500, "the calls that pass are too few to tell")
}
