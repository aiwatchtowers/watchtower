package agentbrowser

import (
	"testing"
	"watchtower/internal/browserwire"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBROWSER02_DomainAllowed(t *testing.T) {
	granted := []string{"example.com", "docs.example.org"}
	for host, want := range map[string]bool{
		"example.com": true, "EXAMPLE.com.": true, "app.example.com": true, "a.b.example.com:8443": true,
		"notexample.com": false, "example.com.evil.net": false, "example.org": false, "docs.example.org": true,
		"x.docs.example.org": true, "": false, "com": false,
	} {
		assert.Equal(t, want, DomainAllowed(host, granted), host)
	}
	for raw, want := range map[string]bool{
		"about:blank": true, "https://app.example.com/x?q=1": true, "http://example.com": true,
		"https://notexample.com/": false, "file:///etc/hosts": false, "javascript:alert(1)": false,
		"data:text/html,x": false, "about:blank#x": false, "": false,
	} {
		assert.Equal(t, want, urlAllowed(raw, granted), raw)
	}
}

// A suffix from the list's private section (a hosting service's shared
// suffix) is refused with a hint to grant the site's own subdomain; an
// ICANN suffix keeps the plain refusal.
func TestGrantDomainSharedHostingSuffix(t *testing.T) {
	_, err := grantDomain("https://github.io/")
	require.Error(t, err)
	assert.Equal(t, "github.io is a shared-hosting suffix: grant the site's own subdomain", err.Error())
	got, err := grantDomain("acme.github.io")
	require.NoError(t, err)
	assert.Equal(t, "acme.github.io", got)
	_, err = grantDomain("co.uk")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is a public suffix, not a site")
}

// BROWSER-02 / final review F3: an IP literal skips the host resolver
// rules, so the client refuses it: no grant is ever an IP, and no URL on
// an IP literal (dotted, IPv6, a bare integer) passes the grant check,
// whatever the grant; an open there never reaches the Desktop.
func TestBROWSER02_IPLiteralsRefused(t *testing.T) {
	for _, d := range []string{"192.0.2.1", "[2001:db8::1]", "http://192.0.2.1/", "2001:db8::1"} {
		_, err := grantDomains([]string{d})
		assert.Error(t, err, d)
	}
	for _, raw := range []string{"http://192.0.2.1/", "https://[2001:db8::1]/", "http://3221225985/", "http://0xc0000201/"} {
		assert.False(t, urlAllowed(raw, []string{"example.com"}), raw)
	}

	f := newCLI(t)
	f.granted(t, optNone, "example.com")
	before := len(f.desk.Cmds())
	_, err := f.run(t, VerbOpen, VerbArgs{URL: "http://192.0.2.1/"})
	requireWireCode(t, err, browserwire.CodeOutsideGrant)
	assert.NotContains(t, f.desk.Cmds()[before:], browserwire.CmdOpen)
}

// The grant check reads a host as the browser does: case, a trailing dot
// and the IDN spelling do not matter, a look-alike suffix does.
func TestDomainAllowed_HostSpelling(t *testing.T) {
	granted, err := grantDomains([]string{"example.com", "bücher.example"})
	require.NoError(t, err)
	for host, want := range map[string]bool{
		"Example.COM.": true, "example.com": true, "xn--bcher-kva.example": true, "Bücher.example": true,
		"www.xn--bcher-kva.example": true, "example.com.evil.net": false, "bucher.example": false,
	} {
		assert.Equal(t, want, DomainAllowed(host, granted), host)
	}
}

// Grants cover the default ports only.
func TestURLAllowedDefaultPortsOnly(t *testing.T) {
	granted := []string{"example.com"}
	for raw, want := range map[string]bool{
		"https://example.com:8443/": false, "http://app.example.com:8080/x": false, "https://example.com:80/": false,
		"https://example.com:443/": true, "http://example.com:80/": true, "https://example.com/": true,
		"ftp://example.com/": false, "ws://example.com/": false, "file:///etc/hosts": false, "": false,
	} {
		assert.Equal(t, want, urlAllowed(raw, granted), raw)
	}
	// A saved origin on another port is not the grant's either.
	st := stateFor(StorageState{Origins: []Origin{
		{Origin: "https://example.com:8443"}, {Origin: "https://example.com"},
	}}, granted)
	require.Len(t, st.Origins, 1)
	assert.Equal(t, "https://example.com", st.Origins[0].Origin)
}
