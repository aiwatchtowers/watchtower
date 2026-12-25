package automations

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/dop251/goja"

	"watchtower/internal/db"
)

// StateModule defines state.get(key), state.set(key, value) and state.all()
// over the run's CommitBuffer (spec §5): reads see the committed state plus
// this run's own sets; sets are committed only with a succeeded run. A value
// JSON cannot represent is a ValidationError at the set call and nothing is
// buffered. In a dry run state.set returns {status:"dry_run"} and its step
// is dry_run (the value is still buffered, so later gets see it; a dry run
// never commits).
//
// A value keeps the sources the run had read when it was set, and a read of it
// marks the run with them (raw_state.go).
func StateModule(b Backends) Module {
	s := stateSDK{db: b.DB, reg: b.Registry}
	return sdkModule{name: "state", fns: map[string]SDKFunc{
		"state.get": s.get,
		"state.set": s.set,
		"state.all": s.all,
	}}
}

type stateSDK struct {
	db  *db.DB
	reg ToolRegistry
}

func stateKey(env *Env, rt *goja.Runtime, call goja.FunctionCall, fn string) (string, error) {
	v, _, err := argAt(env, rt, call, 0)
	if err != nil {
		return "", tooLargeAs(err, ErrNameValidation,
			fmt.Sprintf("%s(key): the key is larger than %d bytes", fn, maxSDKArgBytes))
	}
	key, ok := v.(string)
	if !ok || key == "" {
		return "", validationf("%s(key): key must be a non-empty string", fn)
	}
	return key, nil
}

func (s stateSDK) get(env *Env, call goja.FunctionCall, rt *goja.Runtime) (any, error) {
	key, keyErr := stateKey(env, rt, call, "state.get")
	return env.Call(StepKindState, "get", map[string]any{"key": key}, func(step *Step) (any, error) {
		if keyErr != nil {
			return nil, keyErr
		}
		v, ok := env.Buffer.Get(key)
		switch {
		case !ok:
			return nil, nil // undefined
		case v == nil:
			return json.RawMessage("null"), nil
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		if !holdsNoText(raw) {
			finishStateRead(step, raw, s.rawSources(env, key))
		}
		return json.RawMessage(raw), nil
	})
}

func (s stateSDK) set(env *Env, call goja.FunctionCall, rt *goja.Runtime) (any, error) {
	key, keyErr := stateKey(env, rt, call, "state.set")
	value, valueErr := exportPlain(env.Ctx, rt, call.Argument(1))
	args := map[string]any{"key": key}
	if valueErr == nil {
		args["value"] = value
	}
	return env.CallBuffered(StepKindState, "set", args, func(step *Step) (any, error) {
		switch {
		case keyErr != nil:
			return nil, keyErr
		case errors.Is(valueErr, errArgUndefined):
			return nil, validationf("state.set(%q): undefined is not a JSON value", key)
		case valueErr != nil:
			return nil, tooLargeAs(valueErr, ErrNameStateTooLarge,
				fmt.Sprintf("state.set(%q): the value is larger than the %d-byte state limit", key, MaxStateBytes))
		}
		if err := env.Buffer.Set(key, value, s.stateNote(env)...); err != nil {
			return nil, err
		}
		if env.DryRun {
			return dryRunResult(step, args), nil
		}
		return nil, nil
	})
}

func (s stateSDK) all(env *Env, _ goja.FunctionCall, _ *goja.Runtime) (any, error) {
	return env.Call(StepKindState, "all", nil, func(step *Step) (any, error) {
		all := env.Buffer.All()
		raw, err := json.Marshal(all)
		if err != nil {
			return nil, err
		}
		if len(all) > 0 {
			finishStateRead(step, raw, s.rawSources(env, slices.Collect(maps.Keys(all))...))
		}
		return json.RawMessage(raw), nil
	})
}
