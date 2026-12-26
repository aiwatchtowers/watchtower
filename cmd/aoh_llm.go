package cmd

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"watchtower/internal/providers"
)

var aohLLMCmd = &cobra.Command{
	Use:   "llm",
	Short: "Give the always-on host an AI provider's API key",
}

var aohLLMSetKeyCmd = &cobra.Command{
	Use:   "set-key",
	Short: "Store a provider API key for this host's AI runs (read from stdin)",
	Long: `Reads the API key from stdin (typed without echo on a terminal, or piped)
and stores it in a file only you can read. Every AI run of that provider on
this machine (the daemon's, the chat's, the CLI's) then uses the key in place
of a sign-in, from the next run on; it is meant for the always-on host.
Automation recipes' agent() runs are the exception: their environment never
carries an API key, so they keep the sign-in.
Removing the file returns the runs to the sign-in.`,
	Args: cobra.NoArgs,
	RunE: runAOHLLMSetKey,
}

var aohLLMFlagProvider string

// aohKeyTerminal reports whether stdin is a terminal and, when it is, reads
// one line from it without echo (test seam).
var aohKeyTerminal = func(in io.Reader) (read func() ([]byte, error), ok bool) {
	f, isFile := in.(*os.File)
	if !isFile || !term.IsTerminal(int(f.Fd())) {
		return nil, false
	}
	return func() ([]byte, error) { return readKeyNoEcho(int(f.Fd())) }, true
}

// readKeyNoEcho reads a line without echo. Ctrl-C at the prompt would kill
// the process with the terminal's echo still off (ReadPassword restores it
// only on return), so an interrupt puts the terminal back before exiting.
func readKeyNoEcho(fd int) ([]byte, error) {
	state, err := term.GetState(fd)
	if err != nil {
		return nil, err
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGHUP)
	done := make(chan struct{})
	defer func() { signal.Stop(sigs); close(done) }()
	go func() {
		select {
		case <-sigs:
			_ = term.Restore(fd, state)
			os.Exit(130)
		case <-done:
		}
	}()
	return term.ReadPassword(fd)
}

func init() {
	aohCmd.AddCommand(aohLLMCmd)
	aohLLMCmd.AddCommand(aohLLMSetKeyCmd)
	aohLLMSetKeyCmd.Flags().StringVar(&aohLLMFlagProvider, "provider", "", "the AI provider the key is for")
	_ = aohLLMSetKeyCmd.MarkFlagRequired("provider")
}

func runAOHLLMSetKey(cmd *cobra.Command, _ []string) error {
	provider := strings.TrimSpace(aohLLMFlagProvider)
	if _, ok := providers.APIKeyEnv(provider); !ok {
		return fmt.Errorf("provider %q: %w", provider, providers.ErrNoAPIKeyProvider)
	}
	dir, err := providers.APIKeyDir()
	if err != nil {
		return err
	}
	var key []byte
	if read, ok := aohKeyTerminal(cmd.InOrStdin()); ok {
		fmt.Fprint(cmd.ErrOrStderr(), "API key (not shown): ")
		key, err = read()
		fmt.Fprintln(cmd.ErrOrStderr())
	} else {
		key, err = io.ReadAll(io.LimitReader(cmd.InOrStdin(), 64<<10))
	}
	if err != nil {
		return fmt.Errorf("reading the key: %w", err)
	}
	if err := providers.WriteAPIKey(dir, provider, key); err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Stored the %s API key in %s (mode 0600).\n", provider, providers.APIKeyPath(dir, provider))
	fmt.Fprintln(out, "The next AI run uses it.")
	return nil
}

// checkAOHLLMKeys logs, once at daemon start, which stored API keys
// (`aoh llm set-key`) the provider children will get and which key files
// are refused, by provider and class only (FILES-01): a missing, unreadable
// or malformed file, or one with the wrong mode (with the chmod 600 fix),
// leaves that provider's runs on the sign-in. The keys themselves are read
// at every provider spawn (providers.ChildAPIKeyEnv) and never enter this
// process's environment, so no other child inherits them.
func checkAOHLLMKeys(logger *log.Logger) {
	dir, err := providers.APIKeyDir()
	if err != nil {
		logger.Printf("aoh llm: no data root (%s); AI runs keep the sign-in", errorClass(err))
		return
	}
	env, problems := providers.LoadAPIKeys(dir)
	for _, p := range problems {
		hint := ""
		if p.Class == providers.KeyWrongMode {
			hint = "; run chmod 600 on " + providers.APIKeyPath(dir, p.Provider)
		}
		logger.Printf("aoh llm: the %s API key is not used (%s), its runs keep the sign-in%s", p.Provider, p.Class, hint)
	}
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		logger.Printf("aoh llm: AI runs use the stored API key in %s", name)
	}
}

// errorClass names an error's class for a log line without its text.
func errorClass(err error) string {
	switch {
	case errors.Is(err, os.ErrPermission):
		return "permission"
	case errors.Is(err, os.ErrNotExist):
		return "not_found"
	}
	return "error"
}
