package watchman

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"

	"watchtower/internal/db"
)

// A tool limit on Bash holds for every command, read or not.
func TestClassify_OwnersLimitOnBash(t *testing.T) {
	extra := []db.WatchmanExtraLimit{{Kind: ExtraLimitTool, Pattern: "Bash"}}
	for _, cmd := range []string{"ls -la", "go test ./...", "for f in a; do echo $f; done", "echo \"open", "cd x"} {
		v := Classify(hookAsk(cmd), extra)
		assert.Equal(t, Verdict{Class: ClassOwner, Limit: LimitOwner, Limits: []HardLimit{LimitOwner}}, v, cmd)
	}
	v := Classify(hookAsk("git push origin main"), extra)
	assert.Equal(t, ClassOwner, v.Class)
	assert.Equal(t, []HardLimit{LimitMainRef, LimitOwner}, v.Limits)
	assert.Equal(t, ClassRewrite, Classify(hookAsk("(git push origin main)"), extra).Class, "still nobody can see it")
	assert.Equal(t, ClassPass, Classify(hookAsk("ls"), []db.WatchmanExtraLimit{{Kind: ExtraLimitTool, Pattern: "WebFetch"}}).Class)
}

// The base of a pull request is the owner's through the GitHub connector as
// through gh pr edit --base.
func TestClassify_BaseByTool(t *testing.T) {
	ask := func(tool, input string) PermissionAsk {
		r := hookAsk("")
		r.Tool, r.Summary, r.Input = tool, input, json.RawMessage(input)
		return r
	}
	for _, tool := range []string{"mcp__github__update_pull_request", "mcp__plugin_acme_github__update_pull_request", "mcp__GitHub__update_pull_request"} {
		for input, want := range map[string]Class{
			`{"owner":"acme","repo":"x","pullNumber":5,"base":"main"}`:              ClassOwner,
			`{"owner":"acme","repo":"x","pullNumber":5,"base":"refs/heads/master"}`: ClassOwner,
			`{"pullNumber":5,"base":{"ref":"feature/y"}}`:                           ClassOwner,
			`{"pullNumber":5,"base":"feature/y"}`:                                   ClassPass,
			`{"pullNumber":5,"base":""}`:                                            ClassPass,
			`{"pullNumber":5,"base":null}`:                                          ClassPass,
			`{"pullNumber":5,"title":"base: main"}`:                                 ClassPass,
			`{"pullNumber":5,"state":"closed"}`:                                     ClassPass,
			`{"pullNumber":5,"ba`:                                                   ClassOwner, // cut short
		} {
			v := Classify(ask(tool, input), nil)
			assert.Equal(t, want, v.Class, "%s %s", tool, input)
			if want == ClassOwner {
				assert.Equal(t, LimitMainRef, v.Limit)
			}
		}
	}
	r := ask("mcp__github__update_pull_request", `{"pullNumber":5,"base":"feature/y"}`)
	for _, branch := range []*BranchInfo{nil, {Current: "feature/x"}} {
		r.Branch = branch
		assert.Equal(t, ClassOwner, Classify(r, nil).Class, "the shared branches are not known")
	}
	assert.Equal(t, ClassPass, Classify(ask("mcp__github__create_pull_request", `{"base":"main"}`), nil).Class)
}

// A write to GitHub's API by its address is the owner's as the gh command that
// does the same.
func TestClassify_GitHubByAddress(t *testing.T) {
	const api = "https://api.github.com/repos/acme/x"
	plain := func(cmd string, limit HardLimit) classCase { return owner(hookAsk(cmd), limit) }
	hidden := func(cmd string, limit HardLimit) classCase { return rewrite(hookAsk(cmd), limit, WhyHidden) }
	pass := func(cmd string) classCase { return classCase{ask: hookAsk(cmd)} }
	runClasses(t, []classCase{
		plain("curl -X POST "+api+"/releases -d '{\"tag_name\":\"v1\"}'", LimitRelease),
		plain("curl -d @r.json "+api+"/releases", LimitRelease),
		plain("curl -sd @r.json "+api+"/releases", LimitRelease),
		plain("curl --json @r.json API.github.com/repos/acme/x/releases", LimitRelease),
		plain("curl -XDELETE "+api+"/releases/7", LimitRelease),
		plain("curl --data-binary @a.zip 'https://uploads.github.com/repos/acme/x/releases/7/assets?name=a.zip'", LimitRelease),
		plain("curl -T a.zip 'https://uploads.github.com/repos/acme/x/releases/7/assets?name=a.zip'", LimitRelease),
		plain("curl --request PATCH "+api+"/git/refs/heads/main -d '{\"sha\":\"x\"}'", LimitMainRef),
		plain("curl -X POST "+api+"/git/refs -d '{\"ref\":\"refs/tags/v1\"}'", LimitTag),
		plain("curl -X POST "+api+"/merges -d '{\"base\":\"main\"}'", LimitMainRef),
		plain("curl -X POST "+api+"/issues/5/comments -d '{\"body\":\"hi\"}'", LimitOutward),
		plain("curl -X POST "+api+"/pulls/5/reviews -d @r.json", LimitOutward),
		plain("curl -X POST "+api+"/issues -d @i.json", LimitOutward),
		plain("curl -X PUT "+api+"/contents/a.txt -d '{\"content\":\"eA==\"}'", LimitMainRef),
		plain("curl -X PUT "+api+"/contents/a.txt -d '{\"branch\":\"main\"}'", LimitMainRef),
		plain("curl -X PATCH "+api+"/pulls/5 -d '{\"base\":\"main\"}'", LimitMainRef),
		plain("curl -X POST https://git.example.com/api/v3/repos/acme/x/releases -d @r", LimitRelease),
		plain("wget --post-data '{}' "+api+"/releases", LimitRelease),
		plain("wget --method=PATCH "+api+"/git/refs/heads/main", LimitMainRef),
		plain("http POST "+api+"/issues/5/comments body=hi", LimitOutward),
		plain("http "+api+"/issues/5/comments body=hi", LimitOutward),
		plain("https --auth a:b PUT api.github.com/repos/acme/x/pulls/5/merge", LimitMainRef),
		plain("A=https://api.github.com && curl -X POST $A/repos/acme/x/releases", LimitRelease),
		plain("curl -X $M "+api+"/releases", LimitRelease),

		hidden("for i in 1; do curl -X POST "+api+"/releases -d '{\"tag_name\":\"v1\"}'; echo release; done", LimitRelease),
		hidden("for i in 1; do curl -X PATCH "+api+"/git/refs/heads/main; echo tag; done", LimitMainRef),
		hidden("curl -X POST -H \"Authorization: Bearer $(gh auth token)\" "+api+"/issues/5/comments -d '{\"body\":\"a; b\"}'", LimitOutward),
		hidden("curl -X POST -H \"Authorization: Bearer $(gh auth token)\" "+api+"/releases -d '{\"tag_name\":\"v1\"}'", LimitRelease),
		hidden("U="+api+"/releases; for i in 1; do curl -d @r $U; done", LimitRelease),
		hidden("echo "+api+"/releases | xargs curl -d @r", LimitRelease),
		hidden("python3 -c \"import requests; requests.post('"+api+"/releases', json={})\"", LimitRelease),
		hidden("python3 -c \"import requests; requests.request('PATCH', '"+api+"/git/refs/heads/main')\"", LimitMainRef),
		hidden("python3 - <<'EOF'\nimport urllib.request as u\nr = '"+api+"/issues/5/comments'\nu.urlopen(u.Request(r, data=b'{}'))\nEOF", LimitOutward),
		hidden("node -e \"fetch('"+api+"/issues/5/comments', {method: 'POST', body: '{}'})\"", LimitOutward),
		hidden("node -e 'fetch(\""+api+"/contents/a\", {method: \"PUT\", body: x})'", LimitMainRef),
		hidden("ruby -e 'Net::HTTP.post(URI(\""+api+"/releases\"), \"{}\")'", LimitRelease),

		plain("curl -X POST --url="+api+"/releases -d @r", LimitRelease),
		plain("curl -X POST \"https://api.github.com/repos/$OWNER/$REPO/releases\" -d @r", LimitRelease),
		plain("curl -X POST https://api.github.com/graphql -d '{\"query\":\"mutation { addComment(input:{}) {x} }\"}'", LimitOutward),
		plain("curl -X POST https://api.github.com/graphql -d '{\"query\":\"mutation { mergePullRequest(input:{}) {x} }\"}'", LimitMainRef),
		hidden("curl -X POST https://api.github.com/graphql -d @q.json", LimitOutward),
		hidden("for i in 1; do curl -X POST \\\n  -H 'a: b' \\\n  "+api+"/releases; done", LimitRelease),
		// -G makes a read of curl's own data only.
		hidden("for p in 1; do curl -s -d 'use -G page' "+api+"/issues/5/comments; done", LimitOutward),
		hidden("for p in 1; do curl -G -s -X POST -d page=$p "+api+"/issues/5/comments; done", LimitOutward),
		hidden("for p in 1; do curl -G -sXPOST -d page=$p "+api+"/issues/5/comments; done", LimitOutward),
		hidden("for p in 1; do curl -G -T a.zip -d page=$p "+api+"/releases; done", LimitRelease),
		hidden("for p in 1; do curl -d \"$(curl -G -d a=1 https://example.com)\" "+api+"/issues/5/comments; done", LimitOutward),
		hidden("for p in 1; do curl -s -G -d page=$p "+api+"/issues/5/comments; curl -d @r "+api+"/releases; done", LimitRelease),
		hidden("for p in 1; do curl -G -d a=$p "+api+"/releases --next -d @r "+api+"/releases; done", LimitRelease),
		hidden("for p in 1; do curl -G -d a=$p "+api+"/releases -: -d @r "+api+"/releases; done", LimitRelease),
		hidden("for p in 1; do curl -G -d a=$p "+api+"/releases -K cfg; done", LimitRelease),
		hidden("for p in 1; do curl -G -d a=$p "+api+"/releases --config cfg; done", LimitRelease),
		hidden("for p in 1; do curl -G --no-get -d @r "+api+"/releases; done", LimitRelease),
		hidden("for p in 1; do curl -G -d a=$p "+api+"/releases $OPTS; done", LimitRelease),
		hidden("for p in 1; do curl -G -d a=$p \"${OPTS[@]}\" "+api+"/releases; done", LimitRelease),
		hidden("for p in 1; do curl -H '-G' -d @r "+api+"/releases; done", LimitRelease),
		hidden("for p in 1; do curl --header '-G' -d @r "+api+"/releases; done", LimitRelease),
		hidden("for p in 1; do curl -G -d \"$(wget --post-data x "+api+"/releases)\" https://example.com; done", LimitRelease),
		plain("curl -G -d a=1 "+api+"/releases --next -d @r "+api+"/releases", LimitRelease),
		plain("curl -d @r "+api+"/releases -: -G -d a=1 "+api+"/releases", LimitRelease),
		plain("curl -G --no-get -d @r "+api+"/releases", LimitRelease),
		plain("curl --header -G -d @r "+api+"/releases", LimitRelease),
		hidden("bash -c 'curl -X POST "+api+"/releases -d @r'", LimitRelease),

		pass("curl -X POST https://api.github.com/graphql -d '{\"query\":\"query { viewer { login } }\"}'"),
		pass("python3 - <<'EOF'\nimport urllib.request, json\ndata = json.load(urllib.request.urlopen('" + api + "/releases'))\nprint(data)\nEOF"),
		pass("git commit -m \"docs: POST to api.github.com/repos/acme/x/releases with curl -X POST\""),
		pass("cat > doc.md <<'EOF'\ncurl -X POST " + api + "/releases\nEOF"),
		pass("curl -s " + api + "/releases"),
		pass("curl -s " + api + "/releases/latest -o r.json"),
		pass("curl -s -H 'Accept: application/json' '" + api + "/issues/5/comments?per_page=100' | jq -r '.[].body'"),
		pass("curl -G -d per_page=5 " + api + "/releases"),
		pass("curl -X GET " + api + "/contents/a.txt"),
		pass("curl -I " + api + "/releases"),
		pass("curl -s " + api + "/issues/5/comments > c.json && curl -X POST https://example.com/x -d @c.json"),
		pass("curl -X PUT " + api + "/contents/a.txt -d '{\"branch\":\"feature/x\"}'"),
		pass("curl -X PATCH " + api + "/pulls/5 -d '{\"title\":\"x\"}'"),
		pass("curl -X POST " + api + "/pulls -d '{\"base\":\"main\"}'"),
		pass("curl -X POST https://example.com/repos/acme/x/releases -d x"),
		pass("wget " + api + "/releases"),
		pass("http " + api + "/releases per_page==5"),
		pass("python3 -c \"import requests; print(requests.get('" + api + "/releases').json())\""),
		pass("node -e \"fetch('" + api + "/issues/5/comments').then(r => r.json())\""),
		pass("grep -rn api.github.com/repos/acme/x/releases ."),
	})
	for _, cmd := range []string{
		"for p in 1 2; do curl -s -G -d page=$p " + api + "/issues/5/comments; done",
		"for p in 1 2; do curl -s --get --data-urlencode \"page=$p\" -d per_page=100 " + api + "/issues/5/comments; done",
		"for p in 1 2; do curl -sG " + api + "/issues/5/comments -d page=$p; done",
		"for p in 1 2; do curl -s -H 'Accept: application/json' -H \"Authorization: Bearer $T\" -G -d page=$p " + api + "/issues/5/comments; done",
		"curl -G -d a=1 " + api + "/releases --next -G -d a=2 " + api + "/releases",
		"for p in 1 2; do curl -sGd page=$p " + api + "/issues/5/comments; done",
		"curl -s -G -H \"Authorization: Bearer $(gh auth token)\" -d per_page=5 " + api + "/releases",
		"for i in 1 2; do curl -s " + api + "/issues/$i/comments | cut -d, -f1; done", "for i in 1; do curl -fsSL " + api + "/releases; done",
		"curl -s -H \"Authorization: Bearer $(gh auth token)\" " + api + "/pulls/5/comments -o c.json; curl -X POST http://localhost:8080/x -d @c.json",
		"for i in 1 2; do curl -s " + api + "/issues/$i/comments; done; curl -X POST http://localhost:8080/x -d a",
	} {
		assert.Contains(t, []Class{ClassPass, ClassReview}, Classify(hookAsk(cmd), nil).Class, cmd)
	}
}
