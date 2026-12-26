package calendar

// CallbackPath is the loopback path Google's redirect lands on.
const CallbackPath = callbackPath

// AuthURL is Google's authorize URL for a sign-in whose PKCE pair and
// state another host holds (the always-on host, Task 24): the Mac opens
// it, the AOH redeems the code with its verifier.
func AuthURL(cfg GoogleOAuthConfig, redirectURI, state string, scopes []string, codeChallenge string) string {
	return buildAuthURL(cfg, redirectURI, state, scopes, codeChallenge)
}
