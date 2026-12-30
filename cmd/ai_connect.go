package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"watchtower/internal/connectplay"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
)

// toolsConnect is `ai query --tools connect`: one turn of the Desktop's
// connect assistant (agent connect spec §5.2). The run mounts only
// `watchtower mcp --connect <service>`, whose socket and token ride the
// environment (connectwire.SocketEnv, TokenEnv); its system prompt is
// connectplay.SystemPrompt over the service's playbooks, then the
// Desktop's own (the current state). In browser mode the server also has
// Watchtower's own browser (--connect-browser), the one of the connect run
// that connectBrowserEnv names.
const toolsConnect = "connect"

// checkConnectQuery checks the connect flags against --tools and returns
// the service's playbooks for a connect run (nil otherwise). A connect run
// reads no folder, saves no rows and takes no owner instructions: its
// prompt is a safety contract.
func checkConnectQuery(cmd *cobra.Command) ([]connectplay.Playbook, error) {
	f := cmd.Flags()
	if aiFlagTools != toolsConnect {
		if f.Changed("connect-service") || f.Changed("connect-mode") {
			return nil, errors.New("--connect-service and --connect-mode need --tools connect")
		}
		return nil, nil
	}
	for _, name := range []string{"read-folder", "read-folder-ask", "read-folder-round", "persist", "owner-instructions"} {
		if f.Changed(name) {
			return nil, fmt.Errorf("--tools connect runs without --%s", name)
		}
	}
	if m := connectplay.Mode(aiFlagConnectMode); m != connectplay.ModeBrowser && m != connectplay.ModeWords {
		return nil, fmt.Errorf("--connect-mode must be browser or words, got %q", aiFlagConnectMode)
	}
	pbs, err := connectplay.ForService(aiFlagConnectService, "")
	if err != nil {
		return nil, fmt.Errorf("--connect-service: %w", err)
	}
	return pbs, nil
}

// connectGuides reports whether a provider's agent can guide a connection.
// Only browser and words do: none, and the zero row's "", do not.
func connectGuides(c providers.Capabilities) bool {
	return c.Connect == caps.ConnectBrowser || c.Connect == caps.ConnectWords
}

// connectRunMode is the mode a connect run on provider works in: browser
// only when --connect-mode asks for it and the provider's row has a
// browser, words otherwise. A provider that cannot guide, or that the
// organization's policy blocks, is refused; so is a browser run whose
// environment names no connect run, since it would have no browser.
func connectRunMode(provider string) (connectplay.Mode, error) {
	if err := providers.Allowed(provider); err != nil {
		return "", err
	}
	c := providers.CapsOf(provider)
	if !connectGuides(c) {
		return "", providers.CapabilityError(provider, providers.ToolPreflight,
			fmt.Errorf("the %s provider cannot guide a connection; set it up by hand or pick %s", providers.ByID(provider).ID,
				providers.Names(func(p providers.Provider) bool { return connectGuides(p.Caps) })))
	}
	if connectplay.Mode(aiFlagConnectMode) != connectplay.ModeBrowser || c.Connect != caps.ConnectBrowser {
		return connectplay.ModeWords, nil
	}
	if _, err := connectBrowserRun(os.Getenv); err != nil {
		return "", fmt.Errorf("no browser for this run: %w", err)
	}
	return connectplay.ModeBrowser, nil
}
