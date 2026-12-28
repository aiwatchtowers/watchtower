package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"watchtower/internal/harness/localserver"
	"watchtower/internal/localonly"
	"watchtower/internal/localsetup"
	"watchtower/internal/providers"
)

var aiLocalModelsCmd = &cobra.Command{
	Use:   "models",
	Short: "List the tested local models and which of them suit this Mac",
	Args:  cobra.NoArgs,
	RunE:  runAILocalModels,
}

// aiLocalMachine reads this computer's memory and free space; tests replace it.
var aiLocalMachine = localsetup.ReadMachine

// aiLocalModelsJSON is `ai local models --json`, what the setup window shows.
type aiLocalModelsJSON struct {
	Models []localsetup.Judged `json:"models"`
	// Answer is ready, refused, slow, invalid or elsewhere; "" when the server
	// was not asked: local AI is forbidden, or no model fits the memory.
	Answer       string `json:"server_state"`
	AnswerText   string `json:"server_text"`   // why it is not ready
	OtherProgram bool   `json:"other_program"` // invalid, and what answers is not Ollama
	Version      string `json:"version"`       // "" when it could not be read
	Server       string `json:"server"`
	MemoryGB     int    `json:"memory_gb"`
	FreeGB       int    `json:"free_gb"`
	Allowed      bool   `json:"allowed"` // the organization allows local AI
}

func runAILocalModels(cmd *cobra.Command, _ []string) error {
	file, err := readLocalOnlyFile(localOnlyPath())
	if err != nil {
		return err
	}
	if file.cfg == nil {
		return errors.New(file.refusal())
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("finding the home folder: %w", err)
	}
	machine, err := aiLocalMachine(home)
	if err != nil {
		return err
	}
	machine.Left, _, _ = localsetup.ReadPull(filepath.Dir(localOnlyPath()))

	got := aiLocalModelsJSON{
		Server:   localserver.Registered().ServerAddress(file.cfg.AI),
		MemoryGB: machine.MemoryGB,
		FreeGB:   machine.FreeGB(),
		Allowed:  providers.Allowed(string(localserver.Registered().ID())) == nil,
	}
	if got.Server == "" {
		got.Server = localserver.DefaultBaseURL
	}
	got.Models = localsetup.Judge(localsetup.Models(), machine, nil, "")
	if got.Allowed && got.fitsMemory() {
		installed := got.look(cmd)
		got.Models = localsetup.Judge(localsetup.Models(), machine, installed, got.Version)
	}

	if aiLocalFlagJSON {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(got)
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), got.lines())
	return err
}

// look asks the server what it is and which models it has.
func (l *aiLocalModelsJSON) look(cmd *cobra.Command) (installed []string) {
	ctx, cancel := context.WithTimeout(cmd.Context(), aiLocalLookLimit)
	defer cancel()
	installed, st, err := localserver.Registered().Look(ctx, l.Server, "")
	if err == nil && st.Reachable {
		l.Answer = "ready"
		if l.Version, err = localserver.Registered().Version(ctx, l.Server); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "Ollama's version can't be read: %v\n", err)
		}
		return installed
	}
	answer := localserver.AnswerFrom(st, err)
	l.Answer, l.AnswerText = setupAnswer(answer), localonly.ReasonOf(answer).Text()
	l.OtherProgram = answer == localserver.AnswerInvalid && localserver.Registered().OtherProgram(ctx, l.Server)
	return installed
}

func (l *aiLocalModelsJSON) fitsMemory() bool {
	return slices.ContainsFunc(l.Models, func(m localsetup.Judged) bool { return m.FitsMemory })
}

// setupAnswer is the JSON's word for an answer that is not ready.
func setupAnswer(a localserver.Answer) string {
	if a == localserver.AnswerLate {
		return "slow"
	}
	return string(a)
}

// lines is the list for the terminal, in the setup window's words.
func (l aiLocalModelsJSON) lines() string {
	var lines []string
	for _, m := range l.Models {
		title, about := fmt.Sprintf("%s (%s)", m.Name, m.Tag), m.Line
		if m.Recommended {
			title += " · Recommended"
		}
		if m.Installed {
			title += " · Installed"
		}
		if !m.FitsMemory {
			about = "Needs more memory than this Mac has."
		}
		lines = append(lines, title, "  "+about,
			fmt.Sprintf("  %d GB download · %d GB memory or more", m.DownloadGB, m.MinMemoryGB))
		if m.FitsMemory && !m.FitsDisk {
			lines = append(lines, "  "+m.DiskText(l.FreeGB))
		}
		if m.FitsMemory && m.NeedsNewerServer {
			lines = append(lines, fmt.Sprintf("  %s needs Ollama %s or newer. This Mac has %s.", m.Name, m.MinServer, l.Version))
		}
	}
	lines = append(lines, fmt.Sprintf("This Mac: %d GB memory, %d GB free.", l.MemoryGB, l.FreeGB))
	if !l.fitsMemory() {
		lines = append(lines, "No tested model fits this Mac")
	}
	if l.AnswerText != "" {
		lines = append(lines, l.AnswerText)
	}
	if !l.Allowed {
		lines = append(lines, localonly.Policy.Text())
	}
	return strings.Join(lines, "\n")
}
