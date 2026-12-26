package opencode

import (
	"context"
	"errors"
	"os"
	"strings"

	"watchtower/internal/harness"
	"watchtower/internal/providers"
)

// Models is every model a Watchtower call can use, as `provider/model` in
// OpenCode's order. It is asked on the calls' own private config, so it has
// the providers of the owner's global config that a call has (writeCallConfig),
// and none that a call refuses. OpenCode's own free models are in it: the
// owner may name one.
func Models(ctx context.Context, e harness.Env) ([]string, error) {
	bin := setup{}.binary(ctx, e)
	if err := ctx.Err(); err != nil {
		return nil, typeFailure(err)
	}
	if bin == "" {
		return nil, errNoBinary()
	}
	base := os.Environ()
	owner, err := readOwnerProviders(base)
	if err != nil {
		return nil, err
	}
	dir, err := writeCallConfig(e, noTools, owner)
	if err != nil {
		return nil, err
	}
	out, err := runEnv(ctx, callEnv(ctx, base, bin, dir), bin, "models", "--standalone")
	if err != nil {
		return nil, typeFailure(err)
	}
	models := []string{}
	seen := map[string]bool{}
	for line := range strings.Lines(string(out)) {
		line = strings.TrimSpace(line)
		if line == "" || seen[line] {
			continue
		}
		if !modelLine.MatchString(line) {
			return nil, failure(providers.InvalidOutput, errors.New("OpenCode's list of models has a form this version does not know"))
		}
		seen[line] = true
		if owner.refusalOf(line) != nil {
			continue
		}
		models = append(models, line)
	}
	return models, nil
}

// splitModel is a model setting as OpenCode's session options: the model
// ("provider/model") and, behind a "#", its variant, which ACP calls effort.
func splitModel(spec string) (model, variant string) {
	model, variant, _ = strings.Cut(strings.TrimSpace(spec), "#")
	return model, variant
}
