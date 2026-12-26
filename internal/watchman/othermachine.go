package watchman

import (
	"regexp"
	"slices"
	"strings"
)

// Commands that run elsewhere: in a container, where a delete or an edit is
// not the Mac's and passes, and on another machine over ssh, where a delete
// is the owner's. Whatever else they show (a push, gh) counts as in any
// other command.

var (
	containerPrograms = []string{"docker", "docker-compose", "podman", "podman-compose", "kubectl"}
	// deletes and edits are the words an exec into a container may hold.
	deletes = regexp.MustCompile(`(?i)\b(?:rm|rmdir|unlink|rimraf|trash|rmtree|os\.remove|removedirs|rmSync|unlinkSync)\b|-delete\b`)
	edits   = regexp.MustCompile(`(?i)\b(?:tee|chmod|chown|sed|perl|ruby|mv|cp|ln|install|touch|truncate|dd|rsync|open|write\w*|sort|patch|ed|ex|vim?|curl|wget)\b|>`)
	// sshValued are ssh's options that take the next word.
	sshValued = regexp.MustCompile(`^-[A-Za-z0-9]*[BbcDEeFIiJLlmOoPpQRSWw]$`)
	// sshDeletes is an ssh and a delete behind it, in a text.
	sshDeletes = regexp.MustCompile(`(?:^|[^\w./-])ssh\s[^\n]*\b(?:rm|rmdir|unlink|trash|rimraf)\s`)
	shellName  = regexp.MustCompile(`^(?:\S*/)?(?:ba|z|da|k)?sh$`)
)

// inContainer reports docker, podman or kubectl exec. A run is none: it may
// mount the Mac's folders.
func inContainer(c shellCmd) bool {
	if !slices.Contains(containerPrograms, c.w[0]) {
		return false
	}
	at := slices.Index(c.w, "exec")
	return at > 0 && !slices.Contains(c.w[:at], "run")
}

// overSSH splits an ssh call: its options and host, which may run something
// here (ProxyCommand), and the command for the other machine as one text, ""
// when its words do not show one.
func overSSH(c shellCmd) (options, command string, ok bool) {
	if c.w[0] != "ssh" {
		return "", "", false
	}
	words := c.fileWords().args
	i, ended := 1, false
	skip := func() { // ssh reads options on both sides of the host
		for !ended && i < len(words) && strings.HasPrefix(words[i], "-") {
			ended = words[i] == "--"
			if sshValued.MatchString(words[i]) {
				i++
			}
			i++
		}
	}
	skip()
	i++
	skip()
	i = min(i, len(words))
	return strings.Join(words[:i], " "), strings.Join(words[i:], " "), true
}

// deleters are the programs that delete the files they name.
var deleters = map[string]bool{"rm": true, "rmdir": true, "unlink": true, "trash": true, "rimraf": true}

var codeDelete = regexp.MustCompile(`\b(?:rmtree|os\.remove|removedirs|rmSync|unlinkSync)\b`)

// namesDelete reports a text with a deleting program among its words, or a
// call that deletes. The rm of another program (docker rm) is none.
func namesDelete(text string) bool {
	toks := tokens(text)
	for i, tok := range toks {
		if deleters[programName(tok.text)] && (tok.start || !slices.Contains(otherRm, toks[i-1].text)) || tok.text == "-delete" || codeDelete.MatchString(tok.text) {
			return true
		}
	}
	return false
}

// remoteDeletes reports a command whose program deletes on the other
// machine. behind says a delete stands in it that is no program this reader
// sees, and not only a word that is read or searched for.
func remoteDeletes(command string) (is, behind bool) {
	for _, c := range readCall(command, "").cmds {
		switch {
		case !namesDelete(c.raw):
		case deleters[c.w[0]], inContainer(c), c.w[0] == "find", codeDelete.MatchString(c.raw), startsDelete(c.raw):
			is = true
		case plainReader(c.w), searchCommands[c.w[0]]:
		default:
			behind = true
		}
	}
	return is, behind && !is
}

func deletesBehind(command string) bool {
	_, behind := remoteDeletes(command)
	return behind
}

// startsDelete reports a deleting program at the start of a command in a
// group or a body: (cd x; rm y), do rm $f.
func startsDelete(raw string) bool {
	return slices.ContainsFunc(textCommandsOf(openStrings(raw)), func(command string) bool {
		words := strings.Fields(command)
		for len(words) > 0 && (slices.Contains(startWords, words[0]) || assignment.MatchString(words[0])) {
			words = words[1:]
		}
		if len(words) > 0 && shellName.MatchString(words[0]) { // bash -lc rm x: ssh joined its words
			for words = words[1:]; len(words) > 0 && strings.HasPrefix(words[0], "-"); words = words[1:] {
			}
		}
		return len(words) > 0 && deleters[programName(words[0])]
	})
}
