package cmd

import (
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"watchtower/internal/aoh/link"
	"watchtower/internal/dpop"
	"watchtower/internal/hub"
)

func init() { cobra.OnInitialize(wireAOHDPoP) }

// wireAOHDPoP turns Google's DPoP signing on for this process when it runs
// on a linked always-on host (Task 24): every refresh and API call then
// carries a proof, whatever call site built the config. The key file alone
// counts too, so an unreadable aoh.json never sends a DPoP-bound token as a
// bearer one (Google would answer invalid_grant and the account purge). The
// Mac never has the key: its tokens stay bearer.
func wireAOHDPoP() {
	dir := os.Getenv(hub.EnvHubDir)
	if dir == "" {
		var err error
		if dir, err = hub.DefaultDir(); err != nil {
			return
		}
	}
	dpop.SetHost(aohDPoPSigner(dir))
}

// aohDPoPSigner is the host signer for hub dir dir, or nil on the Mac.
func aohDPoPSigner(dir string) *dpop.Signer {
	if st, ok, err := link.Load(dir); err == nil && ok && st.Role == link.RoleAOH {
		return dpop.NewSigner(dir)
	}
	if _, err := os.Stat(filepath.Join(dir, dpop.KeyFileName)); err == nil {
		return dpop.NewSigner(dir)
	}
	return nil
}
