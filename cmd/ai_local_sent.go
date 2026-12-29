package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/providers"
)

var aiLocalSentCmd = &cobra.Command{
	Use:   "sent",
	Short: "List what was sent to Claude or Codex while the local model was missing",
	Args:  cobra.NoArgs,
	RunE:  runAILocalSent,
}

// aiLocalSentJSON is `ai local sent --json`, newest first.
type aiLocalSentJSON struct {
	Items []aiLocalSentItem `json:"items"`
}

type aiLocalSentItem struct {
	At       string   `json:"at"`  // RFC 3339
	Tag      string   `json:"tag"` // the kind of work
	Sources  []string `json:"sources"`
	Provider string   `json:"provider"`
}

func runAILocalSent(cmd *cobra.Command, _ []string) error {
	sent, err := readLocalSent()
	if err != nil {
		stderrLogf("%v", err)
		return errors.New("Couldn't read the list.") //nolint:staticcheck // ST1005: the settings screen's words
	}
	if aiLocalFlagJSON {
		got := aiLocalSentJSON{Items: []aiLocalSentItem{}}
		for _, s := range sent {
			got.Items = append(got.Items, aiLocalSentItem{
				At: s.At.UTC().Format(time.RFC3339), Tag: s.Tag, Sources: append([]string{}, s.Sources...), Provider: s.Provider,
			})
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(got)
	}
	lines := []string{}
	for _, s := range sent {
		names := make([]string, 0, len(s.Sources))
		for _, id := range s.Sources {
			names = append(names, localSourceName(id))
		}
		provider := s.Provider
		if p, ok := providers.Lookup(provider); ok {
			provider = p.DisplayName
		}
		at := s.At.In(aiLocalNow().Location()).Format(localDayAndTime)
		lines = append(lines, strings.Join([]string{at, s.Tag, strings.Join(names, ", "), provider}, " · "))
	}
	if len(lines) == 0 {
		lines = append(lines, fmt.Sprintf("Nothing was sent to Claude or Codex in the last %d days.", daemon.LocalStateKeep/(24*time.Hour)))
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), strings.Join(lines, "\n"))
	return err
}

func readLocalSent() ([]db.LocalSent, error) {
	file, err := readLocalOnlyFile(localOnlyPath())
	if err != nil {
		return nil, err
	}
	database, err := openLocalWork(file.cfg)
	if err != nil || database == nil {
		return nil, err
	}
	defer database.Close()
	// The program can be newer than the daemon, which makes the table; without
	// it nothing was sent.
	if ok, err := database.HasTable("ai_local_sent"); err != nil || !ok {
		return nil, err
	}
	return database.ListLocalSent(aiLocalNow().Add(-daemon.LocalStateKeep))
}
