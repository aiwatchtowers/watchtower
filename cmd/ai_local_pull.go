package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"watchtower/internal/harness/localserver"
	"watchtower/internal/localonly"
	"watchtower/internal/localsetup"
	"watchtower/internal/netsec"
	"watchtower/internal/providers"
)

var aiLocalPullCmd = &cobra.Command{
	Use:   "pull <model>",
	Short: "Download a tested local model with Ollama, or follow its download",
	Long: "Downloads one of the models of `ai local models`, by name or tag. While it is being downloaded already, " +
		"this shows the same progress and goes on if the other process ends. A stopped download continues from where it was.",
	Args: func(cmd *cobra.Command, args []string) error {
		if aiLocalPullCancel {
			return cobra.NoArgs(cmd, args)
		}
		return cobra.ExactArgs(1)(cmd, args)
	},
	RunE: runAILocalPull,
}

var aiLocalPullCancel bool

func init() {
	aiLocalPullCmd.Flags().BoolVar(&aiLocalPullCancel, "cancel", false, "stop the download, whoever runs it")
}

// runAILocalPull exits 0 only for a finished download, and with --cancel for
// one that is over. The last state it printed says why it exits 1.
func runAILocalPull(cmd *cobra.Command, args []string) error {
	if err := refuseUnderAgent("download a local model"); err != nil {
		return err
	}
	run, shutdown := notifyShutdownContext(cmd.Context(), silentShutdownLogf)
	defer shutdown()
	dir := filepath.Dir(localOnlyPath())
	if aiLocalPullCancel {
		st, err := localsetup.Puller{Dir: dir}.Cancel(run)
		if errors.Is(err, context.Canceled) { // given up by a signal
			return &exitCodeError{code: 1, err: errQuietExit}
		} else if err != nil {
			return err
		}
		return printPull(cmd, st)
	}

	model, ok := localsetup.Find(args[0])
	if !ok {
		var names []string
		for _, m := range localsetup.Models() {
			names = append(names, m.Tag)
		}
		return fmt.Errorf("%q is not a tested model: use %s", args[0], strings.Join(names, " or "))
	}
	puller, err := newAILocalPuller(dir)
	if err != nil {
		return err
	}
	// Writing to a closed pipe ends the process (SIGPIPE), which stops the
	// download with the app; any other failed write does it here.
	run, stop := context.WithCancelCause(run)
	defer stop(nil)
	st, err := puller.Run(run, model, func(st localsetup.PullState) {
		if err := printPull(cmd, st); err != nil {
			stop(err)
		}
	})
	if !aiLocalFlagJSON && st.State != "" {
		fmt.Fprintln(cmd.OutOrStdout()) // the progress stays on one line
	}
	switch {
	case st.State == localsetup.PullDone:
		// Ollama has the model, also when that could not be written down.
		if err != nil {
			fmt.Fprintln(cmd.ErrOrStderr(), err)
		}
		return nil
	case errors.Is(err, context.Canceled):
		return &exitCodeError{code: 1, err: errQuietExit}
	case err != nil:
		return err
	}
	return &exitCodeError{code: 1, err: errQuietExit}
}

func newAILocalPuller(dir string) (localsetup.Puller, error) {
	allowed := func() error {
		if providers.Allowed(string(localserver.Registered().ID())) != nil {
			return errors.New(localonly.Policy.Text())
		}
		return nil
	}
	if err := allowed(); err != nil {
		return localsetup.Puller{}, err
	}
	file, err := readLocalOnlyFile(localOnlyPath())
	if err != nil {
		return localsetup.Puller{}, err
	}
	if file.cfg == nil {
		return localsetup.Puller{}, errors.New(file.refusal())
	}
	server := localserver.Registered().ServerAddress(file.cfg.AI)
	if server == "" {
		server = localserver.DefaultBaseURL
	}
	if u, err := url.Parse(server); err != nil || !netsec.IsLoopbackHost(u.Hostname()) {
		return localsetup.Puller{}, errors.New(localonly.NotThisMac.Text())
	}
	return localsetup.Puller{
		Dir: dir,
		Pull: func(ctx context.Context, model string, progress func(localserver.PullProgress)) error {
			return localserver.Registered().Pull(ctx, server, model, progress)
		},
		Allowed: allowed,
		Machine: func() (localsetup.Machine, error) {
			home, err := os.UserHomeDir()
			if err != nil {
				return localsetup.Machine{}, fmt.Errorf("finding the home folder: %w", err)
			}
			return aiLocalMachine(home)
		},
		Installed: func(ctx context.Context) []string {
			ctx, cancel := context.WithTimeout(ctx, aiLocalLookLimit)
			defer cancel()
			names, _, _ := localserver.Registered().Look(ctx, server, "") // no answer: not known to be there
			return names
		},
	}, nil
}

// printPull prints one JSON line, or the terminal's line over the last one.
func printPull(cmd *cobra.Command, st localsetup.PullState) error {
	if aiLocalFlagJSON {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(st)
	}
	if aiLocalPullCancel {
		_, err := fmt.Fprintln(cmd.OutOrStdout(), pullText(st))
		return err
	}
	_, err := fmt.Fprintf(cmd.OutOrStdout(), "\r%-78s", pullText(st))
	return err
}

func pullText(st localsetup.PullState) string {
	name := st.Model
	if m, ok := localsetup.Find(st.Model); ok {
		name = m.Name
	}
	switch st.State {
	case localsetup.PullDone:
		return name + " is downloaded"
	case localsetup.PullCancelled:
		return "Download cancelled"
	case localsetup.PullFailed:
		if st.ErrorKind == localsetup.PullOffline {
			return "Download stopped. There is no internet connection."
		}
		return "Download failed: " + st.Error
	}
	line := "Downloading " + name
	if st.Total > 0 {
		const gb = 1e9
		line += fmt.Sprintf(" · %d%% · %.1f of %.0f GB", int(float64(st.Done)/float64(st.Total)*100), float64(st.Done)/gb, float64(st.Total)/gb)
	}
	return line
}
