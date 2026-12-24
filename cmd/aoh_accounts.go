package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"watchtower/internal/aoh/accounts"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/caldav"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/hub"
)

var aohAccountsCmd = &cobra.Command{
	Use:   "accounts",
	Short: "List this Mac's accounts with their sign-in state on the always-on host",
	Long: `Run on the Mac. Each account and Quick Connection shows its state on the
always-on host: signed_in, revoked, error, none (not signed in there) or
unknown (the host's list was not read). as_of is when the host wrote its
list, relay_now the relay's clock at this read.`,
	Args: cobra.NoArgs,
	RunE: runAOHAccounts,
}

var aohAccountsFlagJSON bool

func init() {
	aohAccountsCmd.Flags().BoolVar(&aohAccountsFlagJSON, "json", false, "print JSON")
	aohCmd.AddCommand(aohAccountsCmd)
}

func runAOHAccounts(cmd *cobra.Command, _ []string) error {
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return err
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()
	c, err := aohDialHub(false)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	a, err := c.Do(hub.ControlRequest{Op: hub.OpAOHAccounts})
	if err != nil {
		return errors.New("the hub stopped")
	}
	if !a.OK {
		return aohSigninStartError(a.Error)
	}
	var host oauth.HostList
	if a.AOHAccounts != nil {
		host = *a.AOHAccounts
	}
	v, err := oauth.View(cmd.Context(), database.DB, aohMacKey(cfg, database), host)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if aohAccountsFlagJSON {
		return json.NewEncoder(out).Encode(v)
	}
	aohPrintAccounts(out, v)
	return nil
}

// aohMacKey is a Mac account's key as the host keys it: accounts.AccountKey,
// and for an ICS feed the hash of its feed URL (the row holds none).
func aohMacKey(cfg *config.Config, database *db.DB) oauth.KeyFunc {
	return func(source string, id int64) string {
		k, err := accounts.AccountKey(database.DB, source, id)
		if err == nil {
			return k
		}
		if source == "calendar" {
			if cr, err := caldav.NewCredentialStore(cfg.WorkspaceDir(), id).Load(); err == nil && cr != nil && cr.FeedURL != "" {
				return accounts.ICSKey(cr.FeedURL)
			}
		}
		return ""
	}
}

func aohPrintAccounts(out io.Writer, v oauth.AccountsView) {
	if !v.Found {
		_, _ = fmt.Fprintln(out, "The always-on host has not published its list yet.")
	} else {
		_, _ = fmt.Fprintf(out, "As of %s.\n", v.AsOf.Local().Format("2006-01-02 15:04"))
	}
	for _, a := range v.Accounts {
		_, _ = fmt.Fprintf(out, "%-9s %-4d %-40s %s\n", a.Source, a.ID, a.Display, a.HostState)
	}
	for _, c := range v.Connections {
		_, _ = fmt.Fprintf(out, "%-9s %-4d %-40s %s\n", "mcp", c.ID, c.Name, c.HostState)
	}
	for _, a := range v.HostOnly {
		_, _ = fmt.Fprintf(out, "%-9s %-4s %-40s %s (only on the host)\n", a.Source, "-", a.Display, a.State)
	}
	for _, c := range v.HostConnections {
		_, _ = fmt.Fprintf(out, "%-9s %-4s %-40s %s (only on the host)\n", "mcp", "-", c.Name, c.State)
	}
}
