package cmd

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/aiconsent"
	"watchtower/internal/auth"
	"watchtower/internal/config"
	"watchtower/internal/hub"
	"watchtower/internal/providers"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

var configCmd = &cobra.Command{
	Use:   "config",
	Short: "Manage watchtower configuration",
	// PersistentPreRunE runs the one-time legacy digest-gate migration before
	// any config subcommand. Log-only on error (the daemon's own call site
	// does the same) so a migration hiccup never blocks init/set/show. This
	// matters most for `config set`: without it, `config set digest.enabled
	// false` on an unmigrated install would write the legacy signature
	// (digest.enabled=false, no features.migrated marker) and the next
	// MigrateFeatureGates call — a daemon start, or any `features`
	// subcommand — would read that file as a genuine legacy install and
	// cascade nine feature keys off.
	//
	// It calls rootCmd's hook itself because cobra runs only the CLOSEST
	// PersistentPreRunE in the command chain (EnableTraverseRunHooks is
	// unset): declaring one here REPLACES the root's rather than adding to
	// it, so without this line every `config` subcommand would silently
	// skip ensureSchemaFormat.
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		if err := ensureSchemaFormat(cmd, args); err != nil {
			return err
		}
		if _, err := config.MigrateFeatureGates(flagConfig); err != nil {
			log.Printf("warning: legacy feature-gate migration failed: %v", err)
		}
		return nil
	},
}

var configInitCmd = &cobra.Command{
	Use:   "init",
	Short: "Interactive configuration wizard",
	RunE:  runConfigInit,
}

var configSetCmd = &cobra.Command{
	Use:   "set <key> <value>",
	Short: "Set a configuration value using dot-notation",
	Args:  cobra.ExactArgs(2),
	RunE:  runConfigSet,
}

var configShowCmd = &cobra.Command{
	Use:   "show",
	Short: "Show current configuration",
	RunE:  runConfigShow,
}

func init() {
	rootCmd.AddCommand(configCmd)
	configCmd.AddCommand(configInitCmd)
	configCmd.AddCommand(configSetCmd)
	configCmd.AddCommand(configShowCmd)
}

func runConfigInit(cmd *cobra.Command, args []string) error {
	out := cmd.OutOrStdout()
	configPath := flagConfig

	fmt.Fprintln(out, "Watchtower Configuration Wizard")
	fmt.Fprintln(out, "================================")
	fmt.Fprintln(out)

	// A file init could not carry over is reported before any prompt.
	if _, err := readInitConfig(configPath); err != nil {
		return err
	}

	reader := bufio.NewReader(cmd.InOrStdin())
	var workspace, slackToken string

	fmt.Fprintln(out, "How do you want to authenticate?")
	fmt.Fprintln(out, "  [1] OAuth via browser (recommended)")
	fmt.Fprintln(out, "  [2] Paste a Slack token manually")
	fmt.Fprint(out, "Choice [1]: ")
	choice, err := reader.ReadString('\n')
	if err != nil {
		return fmt.Errorf("reading auth choice: %w", err)
	}
	choice = strings.TrimSpace(choice)
	if choice == "" {
		choice = "1"
	}

	if choice == "1" {
		clientID := os.Getenv("WATCHTOWER_OAUTH_CLIENT_ID")
		clientSecret := os.Getenv("WATCHTOWER_OAUTH_CLIENT_SECRET")
		if clientID == "" {
			clientID = auth.DefaultClientID
		}
		if clientSecret == "" {
			clientSecret = auth.DefaultClientSecret
		}
		if clientID == "" || clientSecret == "" {
			return fmt.Errorf("OAuth credentials not configured. Set WATCHTOWER_OAUTH_CLIENT_ID and WATCHTOWER_OAUTH_CLIENT_SECRET environment variables, or use an official release build")
		}

		result, err := auth.Login(cmd.Context(), auth.OAuthConfig{
			ClientID:     clientID,
			ClientSecret: clientSecret,
		}, out)
		if err != nil {
			return fmt.Errorf("oauth login: %w", err)
		}

		slackToken = result.AccessToken
		workspace = sanitizeWorkspaceName(result.TeamName)
		if workspace == "" {
			workspace = result.TeamID
		}

		if result.ExpiresIn > 0 {
			fmt.Fprintf(out, "\nWarning: token expires in %d seconds. Token rotation is not yet supported.\n", result.ExpiresIn)
		}

		fmt.Fprintf(out, "Authenticated to workspace %q (team: %s, user: %s)\n\n", workspace, result.TeamID, result.UserID)
	} else {
		// Manual flow
		fmt.Fprint(out, "Workspace name: ")
		var err error
		workspace, err = reader.ReadString('\n')
		if err != nil {
			return fmt.Errorf("reading workspace name: %w", err)
		}
		workspace = strings.TrimSpace(workspace)
		if workspace == "" {
			return fmt.Errorf("workspace name is required")
		}
		if !config.ValidWorkspaceRe.MatchString(workspace) {
			return fmt.Errorf("workspace name contains invalid characters (only letters, numbers, hyphens, dots, underscores allowed)")
		}

		fmt.Fprint(out, "Slack token (xoxb-... or xoxp-...): ")
		slackToken, err = reader.ReadString('\n')
		if err != nil {
			return fmt.Errorf("reading slack token: %w", err)
		}
		slackToken = strings.TrimSpace(slackToken)
		if slackToken == "" {
			return fmt.Errorf("slack token is required")
		}
	}

	// OAuth credentials are sourced from env vars at runtime — never persisted to config.
	// ai.model is deliberately not seeded: empty means "use the provider
	// registry's tier defaults" (aliases that track new model releases).
	if err := writeInitConfig(configPath, map[string]any{
		"active_workspace":                         workspace,
		"workspaces." + workspace + ".slack_token": slackToken,
		"ai.context_budget":                        config.DefaultAIContextBudget,
		"sync.workers":                             config.DefaultSyncWorkers,
		"sync.initial_history_days":                config.DefaultInitialHistDays,
		"sync.poll_interval":                       config.DefaultPollInterval.String(),
		"sync.sync_threads":                        config.DefaultSyncThreads,
		"sync.sync_on_wake":                        config.DefaultSyncOnWake,
		"digest.enabled":                           config.DefaultDigestEnabled,
		"digest.min_messages":                      config.DefaultDigestMinMsgs,
	}); err != nil {
		return err
	}

	// Create DB directory
	root, err := config.DataRoot()
	if err != nil {
		return err
	}
	dbDir := filepath.Join(root, workspace)
	if err := os.MkdirAll(dbDir, 0o700); err != nil {
		return fmt.Errorf("creating database directory: %w", err)
	}

	fmt.Fprintln(out)
	fmt.Fprintf(out, "Config written to: %s\n", configPath)
	fmt.Fprintf(out, "Database directory: %s\n", dbDir)
	fmt.Fprintln(out, "Run 'watchtower sync' to start syncing your workspace.")

	return nil
}

// knownConfigKeys is the set of recognized configuration keys.
var knownConfigKeys = map[string]bool{
	"active_workspace":                     true,
	"ai.model":                             true,
	"ai.models.light":                      true,
	"ai.models.strong":                     true,
	"ai.provider":                          true,
	"ai.fallback.enabled":                  true,
	"ai.fallback.provider":                 true,
	"ai.fallback.peers":                    true,
	"ai.providers.claude.models.light":     true,
	"ai.providers.claude.models.strong":    true,
	"ai.providers.codex.models.light":      true,
	"ai.providers.codex.models.strong":     true,
	"ai.providers.ollama.models.light":     true,
	"ai.providers.ollama.models.strong":    true,
	"ai.ollama_url":                        true,
	"ai.context_budget":                    true,
	"ai.claude_ai.connectors":              true,
	"ai.claude_ai.disabled_connectors":     true,
	"sync.workers":                         true,
	"sync.initial_history_days":            true,
	"sync.poll_interval":                   true,
	"sync.sync_threads":                    true,
	"sync.sync_on_wake":                    true,
	"digest.enabled":                       true,
	"digest.min_messages":                  true,
	"digest.language":                      true,
	"digest.workers":                       true,
	"memory.enabled":                       true,
	"memory.max_chunk_messages":            true,
	"memory.seed_min_messages":             true,
	"memory.max_episodes_per_window":       true,
	"memory.max_window_messages":           true,
	"memory.batch_max_channels":            true,
	"memory.batch_max_messages":            true,
	"memory.semantic.enabled":              true,
	"memory.semantic.rewrite_max_entities": true,
	"memory.semantic.beliefs_max":          true,
	"memory.semantic.dedupe_max_merges":    true,
	"memory.semantic.age_after_days":       true,
	"memory.semantic.evict_after_days":     true,
	"memory.semantic.evict_max":            true,
	"memory.semantic.concept_min_episodes": true,
	"memory.semantic.concept_max_create":   true,
	"memory.semantic.output_budget":        true,
	"memory.surfaces.chat":                 true,
	"memory.surfaces.briefing":             true,
	"memory.surfaces.reflection":           true,
	"memory.sources.gmail":                 true,
	"memory.sources.calendar":              true,
	"memory.sources.chats":                 true,
	"memory.sources.jira":                  true,
	"memory.renders.digest_compare":        true,
	"memory.sources.operational":           true,
	"memory.surfaces.day_plan":             true,
	"memory.surfaces.meeting_prep":         true,
	"memory.semantic.preferences":          true,
	"memory.focus.enabled":                 true,
	"claude_path":                          true,
	"workbench.default_agent":              true,
	"tracks.enabled":                       true,
	"people.enabled":                       true,
	"targets.next_step.enabled":            true,
	"inbox.enabled":                        true,
	"knowledge.enabled":                    true,
	"ideas.enabled":                        true,
	"ideas.mine_interval_hours":            true,
	"streams.enabled":                      true,
	"streams.interval_hours":               true,
	"briefing.enabled":                     true,
	"briefing.hour":                        true,
	"day_plan.enabled":                     true,
	"calendar.enabled":                     true,
	"gmail.enabled":                        true,
	"jira.enabled":                         true,
	"transcripts.audio_retention_days":     true,
	"features.migrated":                    true,
	"hub.relay_origin":                     true,
	"mac_load.enabled":                     true,
}

// retiredConfigKeys were once accepted but nothing reads them any more;
// `config set` refuses them instead of writing a setting with no effect.
// An existing config.yaml that still carries one loads fine.
var retiredConfigKeys = map[string]bool{
	"digest.action_items_interval":   true,
	"digest.tracks_interval":         true,
	"inbox.max_items_per_run":        true,
	"tracks.min_messages":            true,
	"jira.selected_boards":           true,
	"targets.extract.max_per_call":   true,
	"targets.extract.model":          true,
	"targets.resolver.slack_enabled": true,
	"targets.resolver.jira_enabled":  true,
}

// localOnlyKey is the section naming the sources whose raw text stays on this
// Mac. Its own command is its only writer; `config set` refuses it.
const localOnlyKey = "ai.local_only"

func runConfigSet(cmd *cobra.Command, args []string) error {
	key := args[0]
	value := args[1]
	configPath := flagConfig

	lk := strings.ToLower(key) // viper keys are case-insensitive
	// The owner's background AI answer and the local-only section each have one
	// writer, so a Settings save or a script can never answer for the owner. A
	// parent path ("ai") would replace the whole map and erase both, so it is
	// refused too.
	if strings.HasPrefix(localOnlyKey, lk+".") {
		return fmt.Errorf("%s holds settings that only their own commands write: use \"watchtower ai background allow|pause\" or \"watchtower ai local set\"; nothing was written", key)
	}
	if lk == localOnlyKey || strings.HasPrefix(lk, localOnlyKey+".") {
		return fmt.Errorf("%s is set only by its own command: use \"watchtower ai local set\"; nothing was written", key)
	}
	if lk == backgroundRunsKey {
		return fmt.Errorf("%s is set only by its own command: use \"watchtower ai background allow|pause\"; nothing was written", key)
	}
	if retiredConfigKeys[lk] {
		return fmt.Errorf("%q is retired and has no effect; nothing was written", key)
	}
	// An unknown agent would read as Claude Code without a word (viper keys
	// are case-insensitive).
	if lk == "workbench.default_agent" {
		if _, err := agentkind.ParseLaunchable(value); err != nil {
			return fmt.Errorf("%w; nothing was written", agentkind.LaunchRefusal("workbench.default_agent", value, err))
		}
	}

	// A fallback list entry no provider of this build knows would sit in
	// the file unused (Load reads such a list and diagnostics report it).
	if lk == "ai.fallback.peers" {
		if unknown := config.UnknownFallbackPeers(splitFallbackPeers(value)); len(unknown) > 0 {
			return fmt.Errorf("ai.fallback.peers: unknown AI provider %q; nothing was written", strings.Join(unknown, ", "))
		}
	}

	// A live hub would stay off on a malformed relay origin; "" unsets it
	// (the build's default applies again).
	if lk == "hub.relay_origin" && value != "" {
		if err := hub.CheckRelayOrigin(value); err != nil {
			return fmt.Errorf("hub.relay_origin: %w, got %q; nothing was written", err, value)
		}
	}

	// A provider or agent the organization's policy forbids is refused
	// (#608); the agent kinds are their providers.
	if lk == "ai.provider" || lk == "workbench.default_agent" {
		if err := providers.Allowed(value); err != nil {
			return fmt.Errorf("%w; nothing was written", err)
		}
	}

	// The legacy path keys (claude_path, codex_path) store agents.<id>.path,
	// the key Go reads first and the Desktop writes (#2850); the legacy key
	// itself is left as it was (P3).
	storedKey := key
	if id := config.AgentIDForLegacyPathKey(lk); id != "" {
		storedKey = config.AgentPathKey(id)
	}

	// Warn on unrecognized keys (allow workspace-level keys like workspaces.*.slack_token)
	if !knownConfigKeys[key] && !strings.HasPrefix(key, "workspaces.") && !config.IsAgentPathKey(storedKey) {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: %q is not a recognized config key\n", key)
	}

	// Type-aware parsing: booleans (exact "true"/"false" only), then
	// durations (so "15m" or "900s" are stored correctly), then integers,
	// then fall back to string.
	var typedValue any = value
	if value == "true" {
		typedValue = true
	} else if value == "false" {
		typedValue = false
	} else if i, err := strconv.Atoi(value); err == nil {
		typedValue = i
	} else if _, err := time.ParseDuration(value); err == nil {
		// Store duration strings as-is (e.g., "15m", "900s") so viper
		// can parse them correctly into time.Duration on read.
		typedValue = value
	}
	typedValue, err := claudeAIConfigValue(key, value, typedValue)
	if err != nil {
		return err
	}
	if lk == "ai.fallback.peers" {
		// Stored as a list; "" = the default list.
		typedValue = append([]string{}, splitFallbackPeers(value)...)
	}
	if config.IsAgentPathKey(storedKey) {
		typedValue = value // a path, even one that reads as a number or a bool
	}
	if err := setAIConfigKey(configPath, storedKey, typedValue); err != nil {
		return err
	}

	if storedKey != key {
		fmt.Fprintf(cmd.OutOrStdout(), "Set %s = %s (stored under %s, the key Watchtower reads first; %s is left as it was)\n",
			key, value, storedKey, key)
	} else {
		fmt.Fprintf(cmd.OutOrStdout(), "Set %s = %s\n", key, value)
	}
	if key == "active_workspace" {
		if w := config.WorkspaceDatabaseWarning(value); w != "" {
			fmt.Fprintf(cmd.ErrOrStderr(), "Warning: %s\n", w)
		}
	}
	return nil
}

// splitFallbackPeers is the entries of a comma-separated
// ai.fallback.peers value (blank entries dropped).
func splitFallbackPeers(value string) []string {
	var out []string
	for _, id := range strings.Split(value, ",") {
		if id = strings.TrimSpace(id); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// claudeAIConfigValue types the claude.ai connector switches (#737), which
// the Desktop's Settings writes: ai.claude_ai.connectors must be true or
// false (anything else would fail every later config load), and
// ai.claude_ai.disabled_connectors takes comma-separated display names,
// stored as a list ("" = none disabled; a name "true" or "42" stays a
// name). Any other key keeps typed.
func claudeAIConfigValue(key, value string, typed any) (any, error) {
	switch strings.ToLower(key) {
	case "ai.claude_ai.connectors":
		if _, ok := typed.(bool); !ok {
			return nil, fmt.Errorf("ai.claude_ai.connectors must be true or false, got %q; nothing was written", value)
		}
	case "ai.claude_ai.disabled_connectors":
		names := []string{}
		for _, name := range strings.Split(value, ",") {
			if name = strings.TrimSpace(name); name != "" && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
		return names, nil
	}
	return typed, nil
}

func runConfigShow(cmd *cobra.Command, args []string) error {
	// Check if config file exists before loading
	if _, err := os.Stat(flagConfig); os.IsNotExist(err) {
		fmt.Fprintln(cmd.OutOrStdout(), "No config file found. Run 'watchtower config init' to create one.")
		return nil
	}

	cfg, err := config.Load(flagConfig)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "active_workspace: %s\n", cfg.ActiveWorkspace)
	fmt.Fprintf(out, "ai.provider: %s\n", cfg.AI.Provider)
	fmt.Fprintf(out, "ai.routing_revision: %s\n", providers.RoutingRevision(cfg))
	fmt.Fprintf(out, "ai.model: %s\n", cfg.AI.Model)
	fmt.Fprintf(out, "ai.models.light: %s\n", cfg.AI.Models.Light)
	fmt.Fprintf(out, "ai.models.strong: %s\n", cfg.AI.Models.Strong)
	fmt.Fprintf(out, "ai.ollama_url: %s\n", cfg.AI.OllamaURL)
	fmt.Fprintf(out, "ai.context_budget: %d\n", cfg.AI.ContextBudget)
	fmt.Fprintf(out, "sync.workers: %d\n", cfg.Sync.Workers)
	fmt.Fprintf(out, "sync.initial_history_days: %d\n", cfg.Sync.InitialHistoryDays)
	fmt.Fprintf(out, "sync.poll_interval: %s\n", cfg.Sync.PollInterval)
	fmt.Fprintf(out, "sync.sync_threads: %t\n", cfg.Sync.SyncThreads)
	fmt.Fprintf(out, "sync.sync_on_wake: %t\n", cfg.Sync.SyncOnWake)
	fmt.Fprintf(out, "digest.enabled: %t\n", cfg.Digest.Enabled)
	fmt.Fprintf(out, "digest.min_messages: %d\n", cfg.Digest.MinMessages)
	for name, ws := range cfg.Workspaces {
		if ws.SlackToken != "" {
			fmt.Fprintf(out, "workspaces.%s.slack_token: %s\n", name, maskValue(ws.SlackToken))
		}
	}
	return nil
}

func maskValue(s string) string {
	if len(s) > 5 {
		return s[:5] + "****"
	}
	return "****"
}

// writeInitConfig writes the config wizard's keys. The prompts and the OAuth
// login run before it, outside the lock; inside it the current file is
// re-read (readInitConfig) and only the wizard's keys are set, so a key
// another writer saved meanwhile (the Desktop's agent path,
// ai.background_runs) survives.
func writeInitConfig(configPath string, keys map[string]any) error {
	return config.WithWriteLock(configPath, func(lk *config.WriteLock) error {
		v, err := readInitConfig(configPath)
		if err != nil {
			return err
		}
		for key, val := range keys {
			v.Set(key, val)
		}
		return writeConfigAtomic(lk, v, configPath)
	})
}

// readInitConfig reads the config `config init` will rewrite, as YAML
// whatever the path's extension. A missing file is an empty config. A file
// that cannot be read, does not parse, or holds more than one YAML document
// (the rewrite would keep only the first) is refused, so init never drops
// what it cannot carry over. runConfigInit calls it once before the prompts,
// so a broken file is reported before the owner types anything, and
// writeInitConfig again inside the lock.
func readInitConfig(configPath string) (*viper.Viper, error) {
	v := viper.New()
	v.SetConfigType("yaml")
	raw, err := os.ReadFile(configPath)
	if errors.Is(err, fs.ErrNotExist) {
		return v, nil
	}
	refuse := func(err error) error {
		return fmt.Errorf("existing config %s cannot be carried over (fix or remove it, then run config init again): %w", configPath, err)
	}
	if err != nil {
		return nil, refuse(err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	for docs := 0; ; docs++ {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, refuse(err)
		}
		if docs == 1 {
			return nil, refuse(errors.New("more than one YAML document"))
		}
	}
	if err := v.ReadConfig(bytes.NewReader(raw)); err != nil {
		return nil, refuse(err)
	}
	return v, nil
}

// readConfigForWrite reads the config a writer is about to change, inside
// the write lock. A missing file is an empty config; any other read or parse
// error is returned, so a file that cannot be read is never overwritten with
// only the writer's own keys.
func readConfigForWrite(configPath string) (*viper.Viper, error) {
	v := viper.New()
	v.SetConfigFile(configPath)
	v.SetConfigType("yaml")
	if err := v.ReadInConfig(); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("reading config %s: %w", configPath, err)
	}
	return v, nil
}

// writeConfigAtomic writes viper config to a temp file with 0o600 permissions,
// then atomically renames it into place to avoid a race window where secrets
// could be briefly world-readable. lk is the config write lock the caller
// holds (config.WithWriteLock), inside which it read v; a path lk does not
// cover is refused.
func writeConfigAtomic(lk *config.WriteLock, v *viper.Viper, configPath string) error {
	if !lk.Covers(configPath) {
		return fmt.Errorf("writing config %s: %w", configPath, config.ErrWriteNotLocked)
	}
	// Viper folded keys that differ only in case when it read the file: an
	// ambiguous background AI answer or local-only section is refused, never
	// persisted folded.
	if raw, err := os.ReadFile(configPath); err == nil {
		if err := aiconsent.CheckUnambiguous(raw); err != nil {
			return fmt.Errorf("writing config %s: %w", configPath, err)
		}
		if err := config.CheckLocalOnlyUnambiguous(raw); err != nil {
			return fmt.Errorf("writing config %s: %w", configPath, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("reading config %s: %w", configPath, err)
	}
	dir := filepath.Dir(configPath)

	// Set restrictive umask before creating the temp file so it's never
	// world-readable, even briefly. Restore the original umask afterward.
	oldMask := syscall.Umask(0o077)
	tmp, err := os.CreateTemp(dir, ".watchtower-config-*.yaml")
	syscall.Umask(oldMask)
	if err != nil {
		return fmt.Errorf("creating temp config file: %w", err)
	}
	tmpPath := tmp.Name()
	tmp.Close()

	if err := v.WriteConfigAs(tmpPath); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("writing config: %w", err)
	}

	// Ensure permissions are 0600 even if viper recreated the file.
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("setting config file permissions: %w", err)
	}

	if err := os.Rename(tmpPath, configPath); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("renaming config file: %w", err)
	}
	return nil
}

// setAIConfigKey stages migration and validation before the atomic replacement.
// The read, the migration and the write all run inside the config write lock.
func setAIConfigKey(path, key string, value any) error {
	if !strings.HasPrefix(strings.ToLower(key), "ai.") {
		return setConfigKey(path, key, value)
	}
	return config.WithWriteLock(path, func(lk *config.WriteLock) error {
		return setAIConfigKeyLocked(lk, path, key, value)
	})
}

// fallbackPairKeys are the keys that make up the fallback pair.
var fallbackPairKeys = map[string]bool{"ai.provider": true, "ai.fallback.provider": true, "ai.fallback.enabled": true, "ai.fallback.peers": true}

func setAIConfigKeyLocked(lk *config.WriteLock, path, key string, value any) error {
	v := viper.New()
	v.SetConfigFile(path)
	v.SetConfigType("yaml")
	if err := v.ReadInConfig(); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := providers.MigrateModelBuckets(v); err != nil {
		return err
	}
	if strings.ToLower(key) == "ai.fallback.enabled" {
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("ai.fallback.enabled must be true or false; nothing was written")
		}
	}
	if strings.ToLower(key) == "ai.provider" {
		next, ok := value.(string)
		if !ok || !config.KnownAIProvider(next) {
			return fmt.Errorf("unknown AI provider %q", value)
		}
		if _, exists := v.GetStringMap("ai.providers")[next]; !exists {
			v.Set("ai.providers."+next+".models.light", "")
			v.Set("ai.providers."+next+".models.strong", "")
		}
	}
	v.Set(key, value)
	// Legacy model setters still edit the configured provider's current bucket.
	id := v.GetString("ai.provider")
	if id == "" {
		id = config.DefaultAIProvider
	}
	switch strings.ToLower(key) {
	case "ai.models.light":
		v.Set("ai.providers."+id+".models.light", value)
	case "ai.models.strong", "ai.model":
		var legacy config.Config
		if err := v.Unmarshal(&legacy); err != nil {
			return err
		}
		legacy.AI.Providers = nil
		_, strong := providers.ResolveModelsFor(&legacy, id)
		if legacy.AI.Models.Strong == "" && (legacy.AI.Model == "" || legacy.AI.Model == config.DefaultAIModel) {
			strong = ""
		}
		v.Set("ai.providers."+id+".models.strong", strong)
	}
	var cfg config.Config
	if err := v.Unmarshal(&cfg); err != nil {
		return err
	}
	if err := cfg.AI.Validate(); err != nil {
		return err
	}
	// A key of the fallback pair may not leave the enabled fallback with no
	// pair under a custom ai.fallback.peers list: judged on the staged file,
	// under the write lock, so neither an env override nor a concurrent
	// save hides it. Other keys still save on such a file.
	if fallbackPairKeys[strings.ToLower(key)] && cfg.AI.FallbackPairBroken() {
		return fmt.Errorf("%s: the enabled fallback pair %s/%s is no pair under ai.fallback.peers %s: "+
			"disable fallback (ai.fallback.enabled false) or change the reserve (ai.fallback.provider) first; nothing was written",
			key, id, cfg.AI.Fallback.Provider, strings.Join(cfg.AI.Fallback.PeerList(), ","))
	}
	if err := providers.Allowed(id); err != nil {
		return err
	}
	if cfg.AI.Fallback.Enabled {
		if err := providers.Allowed(cfg.AI.Fallback.Provider); err != nil {
			return err
		}
	}
	return writeConfigAtomic(lk, v, path)
}
