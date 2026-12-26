package watchmanact

import "testing"

func TestWithoutDescription(t *testing.T) {
	const heredoc = "git commit -F - <<'EOF'\nDon't merge\nEOF"
	for _, c := range []struct{ name, in, want string }{
		{"none", "go test ./...", "go test ./..."},
		{"one line", "go test ./...\n# Run the tests", "go test ./..."},
		{"several lines", "go test\n# Run\n# \n# the tests", "go test"},
		{"only a comment", "# nothing", "# nothing"},
		{"below a heredoc", heredoc + "\n# Commit the fix", heredoc},
		{"below two heredocs", "cat <<A <<-\"B\"\nB\nA\n\tB\n# Show", "cat <<A <<-\"B\"\nB\nA\n\tB"},
		{"below closed openers", "(cd a && echo \"$(date +'%d') ${x:-1} `id`\") # done (\n# Show", "(cd a && echo \"$(date +'%d') ${x:-1} `id`\") # done ("},
		{"below a heredoc in $(", "echo \"$(cat <<'E'\nit's (\nE\n)\"\n# Show", "echo \"$(cat <<'E'\nit's (\nE\n)\""},
		// Not surely a description: the text stays whole.
		{"quotes in it", "git commit -m 'a'\n# Commit the owner's \"fix\"", "git commit -m 'a'\n# Commit the owner's \"fix\""},
		{"in an open ${", "echo ${x:-\n# }; gh pr merge 5", "echo ${x:-\n# }; gh pr merge 5"},
		{"in an open $(", "echo $(\n# ); gh pr merge 5", "echo $(\n# ); gh pr merge 5"},
		{"in an open $((", "echo $((\n# )); gh pr merge 5", "echo $((\n# )); gh pr merge 5"},
		{"in an open (", "(\n# ); gh pr merge 5", "(\n# ); gh pr merge 5"},
		{"in an open backquote", "echo `\n# `; gh pr merge 5", "echo `\n# `; gh pr merge 5"},
		{"a heredoc behind an escaped space and #", "tr '#' ' ' <a\\ #<<X | sh\n# gh pr merge 5", "tr '#' ' ' <a\\ #<<X | sh\n# gh pr merge 5"},
		{"a heredoc behind an escaped ; and #", "echo \\;#<<X | sh\n# gh pr merge 5", "echo \\;#<<X | sh\n# gh pr merge 5"},
		{"${ open, nothing closes it below", "echo ${x:-\n# gh pr merge 5", "echo ${x:-\n# gh pr merge 5"},
		{"$( open, nothing closes it below", "echo $(\n# gh pr merge 5", "echo $(\n# gh pr merge 5"},
		{"( open, nothing closes it below", "(ls\n# gh pr merge 5", "(ls\n# gh pr merge 5"},
		{"backquote open, nothing closes it below", "echo `ls\n# gh pr merge 5", "echo `ls\n# gh pr merge 5"},
		{"a heredoc line joined to its closing one", "tr '#' ' ' <<X | sh\na\\\nX\n# gh pr merge 5", "tr '#' ' ' <<X | sh\na\\\nX\n# gh pr merge 5"},
		{"shell text below a complete command", "ls\n# a; gh pr merge 5", "ls\n# a; gh pr merge 5"},
		{"in an open quote", "python3 -c '\n# '; gh pr merge 5", "python3 -c '\n# '; gh pr merge 5"},
		{"in an open $'", "echo $'\\'' '\n# '; gh pr merge 5 #'", "echo $'\\'' '\n# '; gh pr merge 5 #'"},
		{"in an open heredoc", "tr '#' ' ' <<X | sh\n# gh pr merge 5", "tr '#' ' ' <<X | sh\n# gh pr merge 5"},
		{"in the second heredoc", "cat <<A <<B\nB\nA\n# gh pr merge 5", "cat <<A <<B\nB\nA\n# gh pr merge 5"},
		{"delimiter with a dash", "cat <<E-X\nE\n# gh pr merge 5", "cat <<E-X\nE\n# gh pr merge 5"},
		{"an indented closing line", "cat <<E\n\tE\n# gh pr merge 5", "cat <<E\n\tE\n# gh pr merge 5"},
		{"quoted <<", "echo \"<<E\"\n'\nE\n# '; gh pr merge 5", "echo \"<<E\"\n'\nE\n# '; gh pr merge 5"},
		{"after a line continuation", "rm -rf a\\\n# /etc/x", "rm -rf a\\\n# /etc/x"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := withoutDescription(c.in); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}
