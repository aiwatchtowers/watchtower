package cmd

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/company"
	"watchtower/internal/companybundle"
	"watchtower/internal/db"
)

// companyShareBusy bounds a wait for another process's lock when `company
// share` reads the Slack app record.
const companyShareBusy = time.Second

// companyShareResult is what the Invite page shows: the stored company's
// connect link and code and the invitation built from them.
type companyShareResult struct {
	Slug         string `json:"slug"`
	Company      string `json:"company"`
	Link         string `json:"link"`
	Code         string `json:"code"`
	Invitation   string `json:"invitation"`
	SlackAppLink string `json:"slack_app_link"` // "" when this Mac does not know the company's Slack app
	// The best-effort Slack app lookup's envelope: false with the reason when
	// the database could not be opened or read (the link is then "" for that
	// reason, not because the app is unknown).
	SlackAppLinkOK    bool   `json:"slack_app_link_ok"`
	SlackAppLinkError string `json:"slack_app_link_error"`
}

var companyShareCmd = &cobra.Command{
	Use:   "share",
	Short: "Print the invitation for a stored company: connect link, code and the message to send colleagues",
	Args:  cobra.NoArgs,
	RunE:  runCompanyShare,
}

func init() {
	companyCmd.AddCommand(companyShareCmd)
	companyShareCmd.Flags().Bool("json", false, "print JSON")
	companyShareCmd.Flags().String("slug", "", "the stored company (company list)")
	_ = companyShareCmd.MarkFlagRequired("slug")
}

func runCompanyShare(cmd *cobra.Command, _ []string) error {
	slug, _ := cmd.Flags().GetString("slug")
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return err
	}
	// Query-only and never creating: this verb reads and writes nothing.
	open := func() (*db.DB, error) { return db.OpenExisting(cfg.DBPath(), companyShareBusy) }
	res, err := shareCompany(company.NewStore(cfg.WorkspaceDir()), companyForcedBundle(), slug, open, cmd.ErrOrStderr())
	if err != nil {
		return err
	}
	return writeCompanyResult(cmd, res, func(w io.Writer) { _, _ = fmt.Fprintln(w, res.Invitation) })
}

// shareCompany is `company share` for the company stored (or forced) under
// slug. The Slack app id comes from open's database; a database that cannot
// be opened or read (missing, locked, damaged, older than the table) only
// leaves slack_app_link empty, with slack_app_link_ok false, its error, and
// one line on warn.
func shareCompany(store company.Store, forced, slug string, open func() (*db.DB, error), warn io.Writer) (companyShareResult, error) {
	entry, ok, err := store.Get(slug, forced)
	if err != nil {
		return companyShareResult{}, fmt.Errorf("reading company %s: %w", slug, err)
	}
	if !ok {
		return companyShareResult{}, fmt.Errorf("no company %s is stored (see 'watchtower company list')", slug)
	}
	if entry.Bundle.Personal {
		return companyShareResult{}, errors.New("a personal Google project is not a company: there is no invitation for it")
	}
	wire, err := companybundle.Encode(entry.Bundle)
	if err != nil {
		return companyShareResult{}, fmt.Errorf("encoding company %s: %w", slug, err)
	}
	res := companyShareResult{Slug: slug, Company: entry.Bundle.Company, Link: company.ConnectLink(wire), Code: wire,
		SlackAppLinkOK: true}
	if s := entry.Bundle.Slack; s != nil {
		appID, err := slackAppIDFor(open, s.TeamID, s.ClientID)
		if err != nil {
			res.SlackAppLinkOK, res.SlackAppLinkError = false, err.Error()
			_, _ = fmt.Fprintf(warn, "company share: no Slack app link: %v\n", err)
		}
		res.SlackAppLink = company.SlackAppLink(s.TeamID, appID)
	}
	res.Invitation = company.Invitation(res.Company, res.Link, res.Code, res.SlackAppLink)
	return res, nil
}

func slackAppIDFor(open func() (*db.DB, error), teamID, clientID string) (string, error) {
	database, err := open()
	if err != nil {
		return "", err
	}
	defer database.Close()
	appID, err := database.SlackAppIDForClient(teamID, clientID)
	if err != nil {
		return "", err
	}
	return appID, nil
}
