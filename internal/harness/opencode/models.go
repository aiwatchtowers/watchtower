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
// OpenCode's order. It is asked on the calls' own private config, so a
// provider defined only in the owner's opencode.json is not in it, as it is
// not offered to a call either (writeCallConfig). OpenCode's own free models
// are: the owner may name one.
func Models(ctx context.Context, e harness.Env) ([]string, error) {
	bin := setup{}.binary(ctx, e)
	if err := ctx.Err(); err != nil {
		return nil, typeFailure(err)
	}
	if bin == "" {
		return nil, errNoBinary()
	}
	dir, err := writeCallConfig(e, noTools)
	if err != nil {
		return nil, err
	}
	out, err := runEnv(ctx, callEnv(ctx, os.Environ(), bin, dir), bin, "models", "--standalone")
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
