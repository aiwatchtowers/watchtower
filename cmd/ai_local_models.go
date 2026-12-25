package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"watchtower/internal/localonly"
	"watchtower/internal/localsetup"
	"watchtower/internal/ollama"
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
	Models     []localsetup.Judged `json:"models"`
	Ollama     string              `json:"ollama"`      // ready, refused, slow, invalid or elsewhere
	OllamaText string              `json:"ollama_text"` // why it is not ready
	Version    string              `json:"version"`     // "" when it could not be read
	Server     string              `json:"server"`
	MemoryGB   int                 `json:"memory_gb"`
	FreeGB     int                 `json:"free_gb"`
	Allowed    bool                `json:"allowed"` // the organization allows local AI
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

	got := aiLocalModelsJSON{
		Server:   file.cfg.AI.OllamaURL,
		MemoryGB: machine.MemoryGB,
		FreeGB:   int(machine.FreeBytes / 1_000_000_000),
		Allowed:  providers.Allowed("ollama") == nil,
	}
	if got.Server == "" {
		got.Server = ollama.DefaultBaseURL
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), aiLocalLookLimit)
	defer cancel()
	installed, st, err := ollama.Look(ctx, got.Server, "")
	if err == nil && st.Reachable {
		got.Ollama = "ready"
		if got.Version, err = ollama.Version(ctx, got.Server); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "Ollama's version can't be read: %v\n", err)
		}
	} else {
		answer := ollama.AnswerFrom(st, err)
		got.Ollama, got.OllamaText = setupAnswer(answer), localonly.ReasonOf(answer).Text()
	}
	got.Models = localsetup.Judge(localsetup.Models(), machine, installed, got.Version)

	if aiLocalFlagJSON {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(got)
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), got.lines())
	return err
}

// setupAnswer is the JSON's word for an answer that is not ready.
func setupAnswer(a ollama.Answer) string {
	if a == ollama.AnswerLate {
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
			lines = append(lines, fmt.Sprintf("  %s needs %d GB of free space, and this Mac has %d GB.", m.Name, m.NeedsFreeGB(), l.FreeGB))
		}
		if m.FitsMemory && m.NeedsNewerOllama {
			lines = append(lines, fmt.Sprintf("  %s needs Ollama %s or newer. This Mac has %s.", m.Name, m.MinOllama, l.Version))
		}
	}
	lines = append(lines, fmt.Sprintf("This Mac: %d GB memory, %d GB free.", l.MemoryGB, l.FreeGB))
	if !slices.ContainsFunc(l.Models, func(m localsetup.Judged) bool { return m.FitsMemory }) {
		lines = append(lines, "No tested model fits this Mac")
	}
	if l.OllamaText != "" {
		lines = append(lines, l.OllamaText)
	}
	if !l.Allowed {
		lines = append(lines, localonly.Policy.Text())
	}
	return strings.Join(lines, "\n")
}
