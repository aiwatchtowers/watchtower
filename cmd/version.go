package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"watchtower/docs/guide"
	"watchtower/internal/hub"
)

var (
	Version   = "0.29.12"
	Commit    = "unknown"
	BuildDate = "unknown"
	// BuildFlavor names the build profile the artifact was produced with
	// (empty for the default build). Set via -ldflags by scripts/build-app.sh
	// and the Makefile build/install targets.
	BuildFlavor = ""
)

// publicBuild reports the public release build: no build flavor. It is the
// one question the cmd checks ask of the flavor — does this binary bake
// Watchtower's shared OAuth apps (so a client with the baked id is ours, not
// a company's or a developer's)? A dev build (BUILD_FLAVOR=dev, the only
// flavor left since #1988) bakes the developer's own clients, so it is not
// public. The Desktop's twin is WatchtowerCore's BuildFlavor.isPublic.
//
// "Is this a corp build?" is a different question with a different answer
// for dev: the diagnostics report and the hub heartbeat print dev as the
// default build (diagnostics.Flavor, wire.FlavorOf).
func publicBuild() bool { return BuildFlavor == "" }

// The guide's links follow the release tag of a clean version, and the hub's
// heartbeat names the build flavor (ldflags set both before any init runs).
func init() {
	guide.Version = Version
	hub.BuildFlavor = BuildFlavor
}

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print version information",
	RunE: func(cmd *cobra.Command, args []string) error {
		flavor := ""
		if BuildFlavor != "" {
			flavor = fmt.Sprintf(", flavor: %s", BuildFlavor)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "watchtower %s (commit: %s, built: %s%s)\n", Version, Commit, BuildDate, flavor)
		return nil
	},
}

func init() {
	rootCmd.AddCommand(versionCmd)
}
