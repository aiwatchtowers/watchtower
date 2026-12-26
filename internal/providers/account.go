package providers

import (
	"context"
	"errors"
	"sync/atomic"
)

// The routes an Account's AskSignIn reports.
const (
	SignInPlan = "plan" // a subscription sign-in
	SignInKey  = "key"  // an API key, or another API-billed method
	SignInNone = "none" // not signed in
)

var (
	// ErrSignInCLIMissing: AskSignIn found no CLI to ask.
	ErrSignInCLIMissing = errors.New("the provider's CLI is missing")
	// ErrSignInUnreadable: the CLI's answer is not one AskSignIn reads.
	ErrSignInUnreadable = errors.New("the provider's CLI gave an unreadable sign-in answer")
)

// Account is how a provider's CLI authenticates: the harness module's
// answer, so no provider is named here. A provider without one (a local
// server) takes no key and has no sign-in.
type Account struct {
	// KeyEnv is the child environment variable the CLI reads an API key
	// from (always-on hub spec 5.1, `aoh llm set-key`).
	KeyEnv string
	// SignInFile names the file the CLI keeps its plan sign-in in, under
	// home or the CLI's own home variable read through getenv; "" when
	// neither is known. It only names the file; it does not read it. Nil
	// when Watchtower must not look at the provider's sign-in
	// (PLANUSAGE-01): AskSignIn answers instead.
	SignInFile func(home string, getenv func(string) string) string
	// AskSignIn asks the CLI at path ("": the default lookup) how it
	// authenticates and returns a SignIn* route, within ctx. Nil when the
	// sign-in file answers.
	AskSignIn func(ctx context.Context, path string) (route string, err error)
}

// AccountView is the harness registry's accounts, installed by
// internal/harness at init (this package sits below it, as with
// SetCapsView).
type AccountView struct {
	// IDs is every provider with an account.
	IDs func() []string
	Row func(id string) (Account, bool)
}

var accountView atomic.Pointer[AccountView]

// SetAccountView installs the harness registry's accounts. internal/harness
// calls it once, from its init.
func SetAccountView(v AccountView) { accountView.Store(&v) }

// AccountOf is provider's account; false for a provider that has none.
func AccountOf(provider string) (Account, bool) {
	v := accountView.Load()
	if v == nil {
		return Account{}, false
	}
	return v.Row(provider)
}

// accountIDs is every provider with an account, unsorted.
func accountIDs() []string {
	v := accountView.Load()
	if v == nil {
		return nil
	}
	return v.IDs()
}

// SignInFile is the file provider's CLI keeps its plan sign-in in, "" when
// it has none, it is not known, or Watchtower does not look at it.
func SignInFile(provider, home string, getenv func(string) string) string {
	a, ok := AccountOf(provider)
	if !ok || a.SignInFile == nil {
		return ""
	}
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	return a.SignInFile(home, getenv)
}

// AuthFromCLI is whether provider's route is learned by asking its CLI
// (Account.AskSignIn) instead of from a sign-in file Watchtower may look
// at.
func AuthFromCLI(provider string) bool {
	a, ok := AccountOf(provider)
	return ok && a.AskSignIn != nil
}
