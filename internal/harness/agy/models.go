package agy

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/harness"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// maxModelsBytes bounds the answer that is read; the captured one has 160
// bytes.
const maxModelsBytes = 1 << 20

// withModelsTimeout bounds one `agy models`, which asks Google. A test
// replaces it to let the deadline pass at a moment it chooses.
var withModelsTimeout = func(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, 20*time.Second)
}

// Models is every model the signed-in account can use, in agy's order: the ids
// of `agy models`, each with its thought level (splitModel). Like the sign-in
// probe and the plan-usage reader it runs on the owner's root, because only
// `agy acp` takes the flags of another one. It sends no prompt.
func Models(ctx context.Context, e harness.Env) ([]string, error) {
	bin, _ := setup{}.Binary(e)
	if bin == "" {
		return nil, failure(providers.Transport, errNoBinary)
	}
	out, err := readModels(ctx, bin)
	if err != nil {
		return nil, err
	}
	return parseModels(out)
}

// readModels is what `agy models` printed when it ended with exit 0. Its
// progress on stderr goes to the null device. A child it left behind is
// killed.
func readModels(ctx context.Context, bin string) (string, error) {
	ctx, cancel := withModelsTimeout(ctx)
	defer cancel()
	out := &cappedOutput{left: maxModelsBytes}
	cmd := exec.CommandContext(ctx, bin, "models")
	cmd.Env = append(aiconsent.OwnerEnv(os.Environ()), aiconsent.ChildEnv(ctx)...)
	cmd.Stdout = out
	err := runGroup(ctx, cmd)
	killGroup(cmd)
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return "", typeFailure(ctx.Err(), "")
	case out.over:
		return "", errModelsForm()
	case errors.As(err, &exit) && exit.ExitCode() == 1: // signed out (capture models_signed_out)
		return "", failure(providers.Auth, errors.New("Antigravity CLI gave no list of models. "+signInText)) //nolint:staticcheck // ST1005: sentences for the owner
	case err != nil && !errors.Is(err, exec.ErrWaitDelay):
		return "", failure(providers.Transport, logredact.Errorf("Antigravity CLI gave no list of models: %s", logredact.Text(err.Error())))
	}
	return string(out.data), nil
}

func errModelsForm() error {
	return failure(providers.InvalidOutput, errors.New("Antigravity CLI's list of models has a form this version does not know")) //nolint:staticcheck // ST1005: starts with the product name
}

var modelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)

// parseModels reads lines of "<id>\t<name>". One line of another form fails
// the whole list: a part of it would hide a model.
func parseModels(out string) ([]string, error) {
	models, seen := []string{}, map[string]bool{}
	for line := range strings.Lines(out) {
		line = strings.TrimRight(line, "\r\n")
		if strings.TrimSpace(line) == "" {
			continue
		}
		id, _, tabbed := strings.Cut(line, "\t")
		if !tabbed || !modelID.MatchString(id) {
			return nil, errModelsForm()
		}
		if !seen[id] {
			seen[id] = true
			models = append(models, id)
		}
	}
	if len(models) == 0 {
		return nil, errModelsForm()
	}
	return models, nil
}

// splitModel is a listed model as agy's session options: `agy models` lists a
// model once for each thought level, and ACP offers the model and the level
// apart (captures models_signed_in, acp_session_new_signed_in). A name whose
// end is no known level is the model as a whole, and the level stays agy's
// own default.
func splitModel(spec string) (model, level string) {
	for _, level := range []string{"low", "medium", "high", "xhigh"} {
		if model, found := strings.CutSuffix(spec, "-"+level); found && model != "" {
			return model, level
		}
	}
	return spec, ""
}
