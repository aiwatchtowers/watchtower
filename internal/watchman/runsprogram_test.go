package watchman

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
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
		// Mentions, but beside or in a command that is not on the table.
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
		`rg x\|apply_patch .`,
		"rg 'apply_patch$' .",
		"rg apply_patch . # don't stop",
		"grep -rn 'x; apply_patch y' .",
		"echo x > apply_patch",
		"echo 'run (apply_patch)' > notes.txt",
		"rg apply_patch . > out.txt; head out.txt",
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
// text of any shape is read in one pass. The bound is far above that.
func TestRunsProgramLongText(t *testing.T) {
	programs := []string{"apply_patch", "applypatch"}
	const bound = 2 * time.Second
	for _, unit := range []string{"|cat", ";ls 'a'", "{a,b}", "{a,", "$(", "echo $?;", "<<A\n", "cat <<'A'\nA\n", "'", "`", "> a ", " apply_patch", "\\\n"} {
		start := time.Now()
		RunsProgram("rg apply_patch ."+strings.Repeat(unit, 60_000/len(unit)), programs)
		assert.Less(t, time.Since(start), bound, unit)

		long := strings.Repeat(unit, 500_000/len(unit))
		start = time.Now()
		assert.False(t, RunsProgram("apply_patch p;"+long, nil), unit)
		assert.True(t, RunsProgram("rg apply_patch ."+long, programs), unit)
		assert.Less(t, time.Since(start), bound, unit)
	}
}
