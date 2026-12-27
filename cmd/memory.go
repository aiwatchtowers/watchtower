package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/features"
	"watchtower/internal/localonly"
	"watchtower/internal/memory"
	"watchtower/internal/prompts"

	"github.com/spf13/cobra"
)

var memoryCmd = &cobra.Command{
	Use:   "memory",
	Short: "Inspect and manage the assistant memory vault",
}

var memoryStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show node counts, watermark, extraction debt, and the last run",
	RunE:  runMemoryStatus,
}

var memoryReindexCmd = &cobra.Command{
	Use:   "reindex",
	Short: "Drop the SQLite index and rebuild it from the vault",
	RunE:  runMemoryReindex,
}

var memoryResetToCmd = &cobra.Command{
	Use:   "reset-to <commit>",
	Short: "Rewind the memory vault to a past commit and rebuild the index",
	Long: "Operator recovery for a vault whose recent history is wrong. Hard-resets the vault worktree and\n" +
		"HEAD to <commit> (which must be an ancestor of the current HEAD), rebuilds the SQLite index from\n" +
		"the surviving files (MEM-02), and fast-forwards the memory extraction watermarks to now, so\n" +
		"consolidation resumes from the present instead of re-extracting the whole discarded window\n" +
		"(FEAT-03). Refuses while another memory run holds the lock, and while the vault worktree carries\n" +
		"uncommitted changes — a hard reset would discard them. Preview everything with --dry-run first.",
	Args: cobra.ExactArgs(1),
	RunE: runMemoryResetTo,
}

var memoryMigrateSlackIDsCmd = &cobra.Command{
	Use:   "migrate-slack-ids",
	Short: "Rewrite bare Slack ids in the vault to the account-namespaced form",
	Long: "One-off backfill for the ids migration 00048 could not reach: the vault is markdown, so every\n" +
		"alias and ## Provenance ref written before Slack ids became \"<accountID>:<rawID>\" stayed bare and\n" +
		"is invisible to every namespaced lookup. Rewrites them in one commit and rebuilds the index.\n" +
		"Requires exactly one connected Slack account (counting disabled and removed ones) — with two,\n" +
		"which account a bare id belongs to is not guessable. Idempotent: a second run does nothing.",
	RunE: runMemoryMigrateSlackIDs,
}

var memoryOpenCmd = &cobra.Command{
	Use:   "open <ref>",
	Short: "Resolve a node ID or alias and print the node",
	Args:  cobra.ExactArgs(1),
	RunE:  runMemoryOpen,
}

var memoryRecallCmd = &cobra.Command{
	Use:   "recall <query>",
	Short: "Full-text search over memory node titles and bodies",
	Args:  cobra.MinimumNArgs(1),
	RunE:  runMemoryRecall,
}

var memoryConsolidateCmd = &cobra.Command{
	Use:   "consolidate",
	Short: "Run one memory consolidation pass",
	RunE:  runMemoryConsolidate,
}

var memorySeedCmd = &cobra.Command{
	Use:   "seed",
	Short: "Seed skeleton entity pages from natural keys",
	RunE:  runMemorySeed,
}

var memoryIndexCmd = &cobra.Command{
	Use:   "index",
	Short: "Print the full mechanical memory index (index.md)",
	RunE:  runMemoryIndex,
}

var memoryDigestCompareCmd = &cobra.Command{
	Use:   "digest-compare",
	Short: "Render recent channel digests from memory episodes and diff against the legacy pipeline (dark compare-mode)",
	Long: "Owner-facing diagnostic for the Phase-5 render-inversion. Renders each recently legacy-digested\n" +
		"Slack channel window from the memory episodes overlapping it, writes each render to the\n" +
		"memory_digest_shadow side table, and emits a per-channel legacy-vs-memory diff report. The legacy\n" +
		"digest pipeline is a pure read here — no digests/digest_topics row is ever written. Nothing is\n" +
		"user-visible; the report exists for the go/no-go hand-review before any switch off legacy.",
	RunE: runMemoryDigestCompare,
}

var memoryRetrieveCompareCmd = &cobra.Command{
	Use:   "retrieve-compare",
	Short: "Run the Slice B dark retrieval-compare (recall/briefing/meeting_prep) against the current vault/DB",
	Long: "Owner-facing diagnostic for the Phase-5 Slice B unified retrieval ranking. Runs the new\n" +
		"RankByImportance-based retrieval alongside each surface's legacy selection and writes a\n" +
		"per-comparison diff to memory_retrieve_shadow. Every legacy selection (memory_recall's FTS\n" +
		"ranking, briefing's notable-revision order, meeting-prep's confidence order) is a pure read here\n" +
		"— nothing about a live response changes. The report exists for the go/no-go hand-review\n" +
		"before any per-surface switch (see docs/inventory/memory.md).",
	RunE: runMemoryRetrieveCompare,
}

// newMemoryPipelineFactory is the seam tests override to inject a fake
// pipeline (same pattern as cliBuiltinGenerator). The default wires
// the timeout-bounded CLI generator (H8 — the memory phase runs inside the
// daemon cycle holding sync.lock, so a hung claude/codex subprocess here
// freezes every later phase exactly as it would in any other phase; the bound
// applies to `memory consolidate` too, the same trade-off cliPooledGenerator
// already makes for the batch CLI commands), the prompt store, the digest
// language for the extractor's directive, and the caller's logf (the daemon
// passes its logger, the CLI a stderr printf — never nil, or per-window
// failures and quarantine warnings would be dropped silently); NewPipeline
// labels the run source "cli" (the daemon re-labels via SetMemoryPipeline).
var newMemoryPipelineFactory = func(database *db.DB, vault *memory.Vault, cfg *config.Config, logf func(string, ...any)) *memory.Pipeline {
	p := memory.NewPipeline(database, vault, cliBoundedGenerator(cfg), cfg.Memory, logf)
	p.Language = cfg.Digest.Language
	p.SetPromptStore(prompts.New(database, nil))
	return p
}

// memoryStderrLogf returns a pipeline logf that writes one line per call to
// the command's stderr.
func memoryStderrLogf(cmd *cobra.Command) func(string, ...any) {
	return func(format string, args ...any) {
		fmt.Fprintf(cmd.ErrOrStderr(), format+"\n", args...)
	}
}

func init() {
	rootCmd.AddCommand(memoryCmd)
	memoryCmd.AddCommand(memoryStatusCmd, memoryReindexCmd, memoryOpenCmd,
		memoryRecallCmd, memoryConsolidateCmd, memorySeedCmd, memoryIndexCmd,
		memoryDigestCompareCmd, memoryRetrieveCompareCmd,
		memoryResetToCmd, memoryMigrateSlackIDsCmd)

	memoryRecallCmd.Flags().Int("limit", 10, "max results to print")
	memoryResetToCmd.Flags().Bool("dry-run", false, "print what the reset would discard without writing")
	memoryMigrateSlackIDsCmd.Flags().Bool("dry-run", false, "print what would be rewritten without writing")
	memorySeedCmd.Flags().Bool("dry-run", false, "print what would be CREATED without writing (alias stitches and skips are not previewed)")
	memoryDigestCompareCmd.Flags().Duration("since", 7*24*time.Hour, "compare legacy channel digests written within this lookback")
	memoryDigestCompareCmd.Flags().String("out", "docs/specs/memory-digest-compare-report.md", "path to write the markdown compare report")
	memoryRetrieveCompareCmd.Flags().Duration("since", 24*time.Hour, "briefing surface: compare notable revisions since this lookback")
	memoryRetrieveCompareCmd.Flags().String("out", "docs/specs/memory-retrieve-compare-report.md", "path to write the markdown compare report")
	memoryRetrieveCompareCmd.Flags().StringSlice("surface", []string{"recall", "briefing", "meeting_prep"}, "which surfaces to compare (recall, briefing, meeting_prep)")
}

// ── helpers ───────────────────────────────────────────────────────────────────

// memoryConfigAndDB loads the config (with the usual workspace/provider flag
// overrides) and opens the workspace database.
func memoryConfigAndDB() (*config.Config, *db.DB, error) {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := applyProviderOverride(cfg); err != nil {
		return nil, nil, err
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		return nil, nil, fmt.Errorf("invalid config: %w", err)
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return nil, nil, fmt.Errorf("opening database: %w", err)
	}
	return cfg, database, nil
}

// memoryVaultPath is the fixed vault location — WorkspaceDir()/memory, not
// configurable in v1 per the design spec.
func memoryVaultPath(cfg *config.Config) string {
	return filepath.Join(cfg.WorkspaceDir(), "memory")
}

// wireMemoryPipeline attaches the memory consolidation phase to the daemon
// when enabled. The vault is opened lazily by the phase: a vault-open failure
// is recorded as a failed memory run and retried next cycle instead of
// aborting sync or disabling the phase until a restart.
func wireMemoryPipeline(d *daemon.Daemon, database *db.DB, cfg *config.Config, logger *log.Logger) {
	wireMemoryPipelineWithGenerator(d, database, cfg, nil, logger)
}

func wireMemoryPipelineWithGenerator(d *daemon.Daemon, database *db.DB, cfg *config.Config, gen digest.Generator, logger *log.Logger) {
	if !cfg.Memory.Enabled {
		return
	}
	d.SetMemoryPipelineOpener(func() (*memory.Pipeline, error) {
		vault, err := memory.OpenVault(memoryVaultPath(cfg))
		if err != nil {
			return nil, fmt.Errorf("opening memory vault: %w", err)
		}
		p := newMemoryPipelineFactory(database, vault, cfg, logger.Printf)
		if gen != nil {
			p.SetGenerator(gen)
		}
		return p, nil
	})
}

// ── handlers ──────────────────────────────────────────────────────────────────

func runMemoryStatus(cmd *cobra.Command, _ []string) error {
	cfg, database, err := memoryConfigAndDB()
	if err != nil {
		return err
	}
	defer database.Close()
	out := cmd.OutOrStdout()

	// Node counts by type/tier. Tombstones are redirects, not knowledge —
	// excluded from the buckets (matching map.md and memory_map) and reported
	// on their own line.
	rows, err := database.ListMemoryNodes()
	if err != nil {
		return fmt.Errorf("listing memory nodes: %w", err)
	}
	counts := make(map[string]int)
	tombstones := 0
	for _, row := range rows {
		if row.Status == "tombstone" {
			tombstones++
			continue
		}
		counts[row.Type+"/"+row.Tier]++
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Fprintf(out, "Nodes: %d\n", len(rows)-tombstones)
	for _, k := range keys {
		fmt.Fprintf(out, "  %s: %d\n", k, counts[k])
	}
	fmt.Fprintf(out, "Tombstones: %d\n", tombstones)

	// Extraction watermark.
	wm, err := database.MemoryWatermark()
	if err != nil {
		return err
	}
	if wm == 0 {
		fmt.Fprintln(out, "Watermark: none (no messages extracted yet)")
	} else {
		fmt.Fprintf(out, "Watermark: %.6f (%s)\n", wm, time.Unix(int64(wm), 0).UTC().Format(time.RFC3339))
	}

	// Debt estimate: extractable messages above the watermark, capped at one
	// chunk — at the cap the real debt may be larger, hence the "+".
	msgs, err := database.ListMemoryExtractMessages(wm, cfg.Memory.MaxChunkMessages)
	if err != nil {
		return err
	}
	suffix := ""
	if cfg.Memory.MaxChunkMessages > 0 && len(msgs) >= cfg.Memory.MaxChunkMessages {
		suffix = "+"
	}
	fmt.Fprintf(out, "Extraction debt: %d%s messages\n", len(msgs), suffix)

	// Last memory pipeline run.
	var (
		runID             int64
		items             int
		source, status    string
		errMsg, startedAt string
	)
	err = database.QueryRow(`SELECT id, source, status, COALESCE(error_msg, ''), items_found, started_at
		FROM pipeline_runs WHERE pipeline = 'memory' ORDER BY id DESC LIMIT 1`).
		Scan(&runID, &source, &status, &errMsg, &items, &startedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fmt.Fprintln(out, "Last run: none")
	case err != nil:
		return fmt.Errorf("reading last memory run: %w", err)
	default:
		fmt.Fprintf(out, "Last run: #%d %s (%s) started %s — %d items", runID, status, source, startedAt, items)
		if errMsg != "" {
			fmt.Fprintf(out, " — error: %s", errMsg)
		}
		fmt.Fprintln(out)
	}
	return nil
}

func runMemoryReindex(cmd *cobra.Command, _ []string) error {
	cfg, database, err := memoryConfigAndDB()
	if err != nil {
		return err
	}
	defer database.Close()
	out := cmd.OutOrStdout()

	// Reindex rewrites the whole index from the vault files, so it must not
	// interleave with a consolidation run writing them.
	vault, unlock, err := openVaultForRecovery(cfg)
	if err != nil {
		return err
	}
	if vault == nil {
		fmt.Fprintln(out, "Memory vault not initialized; nothing to reindex.")
		return nil
	}
	defer unlock()

	stats, err := memory.Rebuild(vault, database, memoryStderrLogf(cmd))
	if err != nil {
		return err
	}
	rows, err := database.ListMemoryNodes()
	if err != nil {
		return fmt.Errorf("listing memory nodes: %w", err)
	}
	fmt.Fprintf(out, "Reindexed %d nodes from the vault.\n", len(rows))
	if stats.Quarantined > 0 {
		fmt.Fprintf(out, "%d file(s) quarantined (parse/index failure — see warnings above).\n", stats.Quarantined)
	}
	return nil
}

// openVaultForRecovery opens an existing vault and takes the memory lock — the
// runMemoryReindex preamble, shared by the two recovery commands because both
// rewrite the vault and its index wholesale and must never interleave with a
// consolidation run. A held lock is refused by naming the holder's pid.
// A missing vault is not an error: the vault is returned as nil with no error,
// and the caller prints its own "nothing to do" line.
func openVaultForRecovery(cfg *config.Config) (*memory.Vault, func(), error) {
	vault, err := memory.OpenExistingVault(memoryVaultPath(cfg))
	if errors.Is(err, memory.ErrVaultNotInitialized) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	unlock, err := vault.Lock()
	if errors.Is(err, memory.ErrLocked) {
		if pid, ok := vault.LockHolderPID(); ok {
			return nil, nil, fmt.Errorf("%w (held by pid %d — stop the daemon or wait for that run to finish)", memory.ErrLocked, pid)
		}
		return nil, nil, fmt.Errorf("%w (stop the daemon or wait for that run to finish)", memory.ErrLocked)
	}
	if err != nil {
		return nil, nil, err
	}
	return vault, unlock, nil
}

func runMemoryResetTo(cmd *cobra.Command, args []string) error {
	if err := aohMemoryRefusal(); err != nil {
		return err
	}
	dryRun, _ := cmd.Flags().GetBool("dry-run")
	cfg, database, err := memoryConfigAndDB()
	if err != nil {
		return err
	}
	defer database.Close()
	out := cmd.OutOrStdout()

	vault, unlock, err := openVaultForRecovery(cfg)
	if err != nil {
		return err
	}
	if vault == nil {
		fmt.Fprintln(out, "Memory vault not initialized; nothing to reset.")
		return nil
	}
	defer unlock()

	plan, err := memory.PlanReset(vault, args[0])
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Current HEAD:      %s\n", plan.Head)
	fmt.Fprintf(out, "Target commit:     %s\n", plan.Target)
	fmt.Fprintf(out, "Commits discarded: %d\n", plan.CommitsDropped)
	fmt.Fprintf(out, "Files removed:     %d\n", plan.FilesRemoved)
	fmt.Fprintf(out, "Ignored files preserved: %d\n", plan.IgnoredFiles)
	if plan.DirtyCount > 0 {
		fmt.Fprintf(out, "Uncommitted changes: %d (%s) — a hard reset would discard them\n",
			plan.DirtyCount, strings.Join(plan.Dirty, ", "))
	}
	if dryRun {
		fmt.Fprintln(out, "Dry run — nothing written.")
		return nil
	}
	if plan.Head == plan.Target {
		fmt.Fprintln(out, "HEAD is already at the target commit — nothing to reset.")
		return nil
	}

	stats, err := memory.ResetTo(vault, database, plan, memoryStderrLogf(cmd))
	if err != nil {
		return err
	}
	// The watermarks come first: everything below is reporting, and a reporting
	// failure must not leave the vault reset but the watermarks un-stamped.
	if err := features.FastForward("memory", database, time.Now(), features.Deps{}); err != nil {
		return fmt.Errorf("the vault is reset and reindexed, but fast-forwarding the memory watermarks failed: %w", err)
	}
	fmt.Fprintf(out, "Vault reset to %s (%d ignored file(s) preserved).\n", plan.Target, plan.IgnoredFiles)
	if rows, lerr := database.ListMemoryNodes(); lerr != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "note: could not count the reindexed nodes: %v\n", lerr)
	} else {
		fmt.Fprintf(out, "Reindexed %d nodes.\n", len(rows))
	}
	if stats.Quarantined > 0 {
		fmt.Fprintf(out, "%d file(s) quarantined (parse/index failure — see warnings above).\n", stats.Quarantined)
	}
	fmt.Fprintln(out, "Memory extraction watermarks fast-forwarded to now (the discarded window is not re-extracted).")
	return nil
}

func runMemoryMigrateSlackIDs(cmd *cobra.Command, _ []string) error {
	if err := aohMemoryRefusal(); err != nil {
		return err
	}
	dryRun, _ := cmd.Flags().GetBool("dry-run")
	cfg, database, err := memoryConfigAndDB()
	if err != nil {
		return err
	}
	defer database.Close()
	out := cmd.OutOrStdout()

	vault, unlock, err := openVaultForRecovery(cfg)
	if err != nil {
		return err
	}
	if vault == nil {
		fmt.Fprintln(out, "Memory vault not initialized; nothing to migrate.")
		return nil
	}
	defer unlock()

	stats, err := memory.MigrateSlackIDs(vault, database, dryRun, memoryStderrLogf(cmd))
	if err != nil {
		return err
	}
	printSlackIDMigration(out, stats, dryRun)
	return nil
}

// printSlackIDMigration renders one migration pass: the counts, the sample of
// rewrites, and what was (or was not) written.
func printSlackIDMigration(out io.Writer, stats memory.SlackIDMigration, dryRun bool) {
	if stats.NodesChanged == 0 {
		fmt.Fprintln(out, "Nothing to migrate — the vault carries no bare Slack ids.")
	} else {
		fmt.Fprintf(out, "Slack account:       %d\n", stats.AccountID)
		fmt.Fprintf(out, "Nodes to rewrite:    %d (%s)\n", stats.NodesChanged, formatNodeTypeCounts(stats.ByType))
		fmt.Fprintf(out, "Alias rewrites:      %d\n", stats.AliasRewrites)
		fmt.Fprintf(out, "Provenance rewrites: %d\n", stats.ProvenanceRewrites)
	}
	if stats.Conflicts > 0 {
		fmt.Fprintf(out, "%d alias(es) left alone — the namespaced form already belongs to another page (merge them instead).\n", stats.Conflicts)
	}
	if stats.Unreadable > 0 {
		fmt.Fprintf(out, "%d file(s) skipped (unparseable — see warnings above).\n", stats.Unreadable)
	}
	// Every alias rewrite is printed (a wrong one changes a page's identity —
	// this list is what the operator checks before the real run); provenance
	// rewrites are many and mechanical, so those are a sample.
	if len(stats.AliasSamples) > 0 {
		fmt.Fprintln(out, "Alias rewrites (all):")
		for _, s := range stats.AliasSamples {
			fmt.Fprintf(out, "  %s\n", s)
		}
	}
	if len(stats.ProvenanceSamples) > 0 {
		fmt.Fprintf(out, "Provenance rewrites (first %d):\n", len(stats.ProvenanceSamples))
		for _, s := range stats.ProvenanceSamples {
			fmt.Fprintf(out, "  %s\n", s)
		}
	}
	switch {
	case dryRun:
		fmt.Fprintln(out, "Dry run — nothing written.")
	case stats.Committed:
		fmt.Fprintln(out, "Vault committed (memory(migrate)) and index rebuilt.")
	}
}

// formatNodeTypeCounts renders a node-type histogram in a stable order.
func formatNodeTypeCounts(counts map[string]int) string {
	types := make([]string, 0, len(counts))
	for t := range counts {
		types = append(types, t)
	}
	sort.Strings(types)
	parts := make([]string, len(types))
	for i, t := range types {
		parts[i] = fmt.Sprintf("%s %d", t, counts[t])
	}
	return strings.Join(parts, ", ")
}

func runMemoryOpen(cmd *cobra.Command, args []string) error {
	cfg, database, err := memoryConfigAndDB()
	if err != nil {
		return err
	}
	defer database.Close()
	out := cmd.OutOrStdout()

	vault, err := memory.OpenExistingVault(memoryVaultPath(cfg))
	if errors.Is(err, memory.ErrVaultNotInitialized) {
		fmt.Fprintln(out, "Memory vault not initialized (memory may be disabled, or consolidation has not run yet).")
		return nil
	}
	if err != nil {
		return err
	}
	n, err := memory.Resolve(vault, database, args[0])
	if errors.Is(err, memory.ErrNotFound) {
		fmt.Fprintf(out, "No memory node for %q.\n", args[0])
		return nil
	}
	if err != nil {
		return err
	}

	fmt.Fprintf(out, "%s  %s/%s  %s", n.ID, n.Type, n.Tier, n.Status)
	if len(n.Aliases) > 0 {
		fmt.Fprintf(out, "  aliases: %s", strings.Join(n.Aliases, ", "))
	}
	fmt.Fprintf(out, "\n\n%s", n.Body)
	return nil
}

// runMemoryIndex prints the mechanical full listing (index.md — the browsing
// surface the two-tier world map split created; map.md stays the hot summary).
func runMemoryIndex(cmd *cobra.Command, _ []string) error {
	cfg, database, err := memoryConfigAndDB()
	if err != nil {
		return err
	}
	defer database.Close()
	out := cmd.OutOrStdout()

	content, err := os.ReadFile(filepath.Join(memoryVaultPath(cfg), "index.md"))
	if os.IsNotExist(err) {
		fmt.Fprintln(out, "Memory index not generated yet (run consolidation first).")
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading memory index: %w", err)
	}
	fmt.Fprint(out, string(content))
	return nil
}

func runMemoryRecall(cmd *cobra.Command, args []string) error {
	limit, _ := cmd.Flags().GetInt("limit")
	_, database, err := memoryConfigAndDB()
	if err != nil {
		return err
	}
	defer database.Close()
	out := cmd.OutOrStdout()

	hits, err := database.SearchMemoryFTS(strings.Join(args, " "), limit)
	if err != nil {
		return err
	}
	if len(hits) == 0 {
		fmt.Fprintln(out, "No matches.")
		return nil
	}
	for _, h := range hits {
		fmt.Fprintf(out, "%s  [%s]  %s — %s\n", h.ID, h.Type, h.Title, h.Snippet)
	}
	return nil
}

func runMemoryConsolidate(cmd *cobra.Command, _ []string) error {
	if err := aohMemoryRefusal(); err != nil {
		return err
	}
	cfg, database, err := memoryConfigAndDB()
	if err != nil {
		return err
	}
	defer database.Close()
	out := cmd.OutOrStdout()

	if !cfg.Memory.Enabled {
		fmt.Fprintln(out, "Memory is disabled (memory.enabled = false in config); nothing to do.")
		return nil
	}

	vault, err := memory.OpenVault(memoryVaultPath(cfg))
	if err != nil {
		return err
	}
	pipe := newMemoryPipelineFactory(database, vault, cfg, memoryStderrLogf(cmd))

	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	stats, err := pipe.Run(ctx)
	if err != nil {
		return fmt.Errorf("memory consolidation: %w", err)
	}

	if stats.OwnerEditsCommitted {
		fmt.Fprintln(out, "Owner edits committed first (memory(owner-edit)).")
	}
	fmt.Fprintf(out, "Consolidation done: %d entities seeded, %d episodes from %d windows (%d failed, %d messages, %d refs rejected).\n",
		stats.Seeded, stats.Episodes, stats.Windows, stats.WindowsFailed, stats.Messages, stats.RefsRejected)
	if q := stats.WindowsQuarantined; q > 0 {
		fmt.Fprintf(out, "Warning: %d extraction window(s) quarantined after repeated failures — their messages are skipped (see memory_extract_failures).\n", q)
	}
	if q := stats.Reconciled.Quarantined; q > 0 {
		fmt.Fprintf(out, "Warning: %d vault file(s) quarantined during reconcile (parse/index failure — see warnings above).\n", q)
	}
	if wait := localonly.AsWait(stats.Waits); wait != nil {
		return wait // what was extracted before it is stored
	}
	return nil
}

func runMemoryDigestCompare(cmd *cobra.Command, _ []string) error {
	since, _ := cmd.Flags().GetDuration("since")
	outPath, _ := cmd.Flags().GetString("out")
	cfg, database, err := memoryConfigAndDB()
	if err != nil {
		return err
	}
	defer database.Close()
	out := cmd.OutOrStdout()

	if !cfg.Memory.Enabled {
		fmt.Fprintln(out, "Memory is disabled (memory.enabled = false in config); nothing to compare.")
		return nil
	}

	vault, err := memory.OpenVault(memoryVaultPath(cfg))
	if err != nil {
		return err
	}
	pipe := newMemoryPipelineFactory(database, vault, cfg, memoryStderrLogf(cmd))

	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	stats, err := pipe.CompareDigests(ctx, time.Now().Add(-since))
	if err != nil {
		return fmt.Errorf("digest compare: %w", err)
	}

	report := memory.RenderCompareReport(stats, time.Now())
	if err := os.MkdirAll(filepath.Dir(outPath), 0o700); err != nil {
		return fmt.Errorf("creating report directory: %w", err)
	}
	if err := os.WriteFile(outPath, []byte(report), 0o600); err != nil {
		return fmt.Errorf("writing compare report to %s: %w", outPath, err)
	}

	fmt.Fprintf(out, "Digest compare done: %d channel(s) shadowed (%d failed, %d invented refs dropped).\n",
		stats.ShadowsWritten, stats.Failed, stats.RefsRejected)
	if stats.ShadowsWritten == 0 {
		fmt.Fprintf(out, "No legacy channel digests found in the last %s — nothing to render.\n", since)
	}
	fmt.Fprintf(out, "Report written to %s\n", outPath)
	return nil
}

func runMemoryRetrieveCompare(cmd *cobra.Command, _ []string) error {
	since, _ := cmd.Flags().GetDuration("since")
	outPath, _ := cmd.Flags().GetString("out")
	surfaces, _ := cmd.Flags().GetStringSlice("surface")
	cfg, database, err := memoryConfigAndDB()
	if err != nil {
		return err
	}
	defer database.Close()
	out := cmd.OutOrStdout()

	if !cfg.Memory.Enabled {
		fmt.Fprintln(out, "Memory is disabled (memory.enabled = false in config); nothing to compare.")
		return nil
	}

	vault, err := memory.OpenExistingVault(memoryVaultPath(cfg))
	if errors.Is(err, memory.ErrVaultNotInitialized) {
		fmt.Fprintln(out, "Memory vault not initialized; nothing to compare.")
		return nil
	}
	if err != nil {
		return err
	}

	stats, err := memory.RunRetrieveCompare(database, vault, time.Now().Add(-since), surfaces)
	if err != nil {
		return fmt.Errorf("retrieve compare: %w", err)
	}

	report := memory.RenderRetrieveCompareReport(stats, time.Now())
	if err := os.MkdirAll(filepath.Dir(outPath), 0o700); err != nil {
		return fmt.Errorf("creating report directory: %w", err)
	}
	if err := os.WriteFile(outPath, []byte(report), 0o600); err != nil {
		return fmt.Errorf("writing compare report to %s: %w", outPath, err)
	}

	fmt.Fprintf(out, "Retrieve compare done: recall %d (failed %d), briefing %d, meeting_prep %d.\n",
		stats.RecallCompared, stats.Failed, stats.BriefingCompared, stats.MeetingPrepCompared)
	fmt.Fprintf(out, "Report written to %s\n", outPath)
	return nil
}

func runMemorySeed(cmd *cobra.Command, _ []string) error {
	dryRun, _ := cmd.Flags().GetBool("dry-run")
	if !dryRun {
		if err := aohMemoryRefusal(); err != nil {
			return err
		}
	}
	cfg, database, err := memoryConfigAndDB()
	if err != nil {
		return err
	}
	defer database.Close()
	out := cmd.OutOrStdout()

	if !dryRun {
		vault, err := memory.OpenVault(memoryVaultPath(cfg))
		if err != nil {
			return err
		}
		// Seeding writes vault commits + index rows: exclude concurrent
		// consolidation/reindex runs.
		unlock, err := vault.Lock()
		if err != nil {
			return err
		}
		defer unlock()
		n, err := memory.SeedEntities(vault, database, memory.SeedConfig{
			MinMessages: cfg.Memory.SeedMinMessages, WindowDays: memorySeedWindowDays,
		}, memoryStderrLogf(cmd))
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Seeded %d entities.\n", n)
		return nil
	}

	candidates, err := listMemorySeedCandidates(database, cfg.Memory.SeedMinMessages)
	if err != nil {
		return err
	}
	printed := 0
	for _, c := range candidates {
		// Same idempotency filter as SeedEntities: a candidate ANY of whose
		// aliases already resolves is stitched onto that page, not created.
		owned, err := memorySeedCandidateOwned(database, c.aliases)
		if err != nil {
			return err
		}
		if owned {
			continue // already seeded (or manually created)
		}
		if printed == 0 {
			fmt.Fprintln(out, "Would create (dry run, nothing written):")
		}
		fmt.Fprintf(out, "  - %s (aliases: %s)\n", c.title, strings.Join(c.aliases, ", "))
		printed++
	}
	if printed == 0 {
		fmt.Fprintln(out, "Nothing to create.")
	}
	// The real pass also appends missing aliases to pages that already exist
	// (identity stitching) and stands down on candidates spanning two pages.
	// Previewing those needs the vault, which the dry run deliberately does not
	// open, so say plainly that this list covers creates only.
	fmt.Fprintln(out, "(Creates only — alias stitches onto existing pages and skips are not previewed.)")
	return nil
}

// ── seed dry-run listing ──────────────────────────────────────────────────────

// memorySeedCandidateOwned reports whether any of a candidate's aliases already
// resolves to a node — the dry run's mirror of SeedEntities's every-alias
// idempotency check, so the preview never announces a page the real run would
// merely stitch an alias onto.
func memorySeedCandidateOwned(database *db.DB, aliases []string) (bool, error) {
	for _, a := range aliases {
		_, err := database.LookupMemoryAlias(a)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, sql.ErrNoRows):
		default:
			return false, fmt.Errorf("looking up alias %q: %w", a, err)
		}
	}
	return false, nil
}

// memorySeedWindowDays mirrors internal/memory's unexported seedWindowDays
// (the 30-day activity lookback from the design spec).
const memorySeedWindowDays = 30

// memorySeedCandidate is one would-be entity for the dry-run listing.
type memorySeedCandidate struct {
	title   string
	aliases []string
}

// listMemorySeedCandidates mirrors the read-only candidate queries of
// internal/memory's SeedEntities (people, channels, Jira project keys).
// internal/memory exports no dry-run listing, so the queries are duplicated
// here rather than adding a mode to the pipeline package.
func listMemorySeedCandidates(database *db.DB, minMessages int) ([]memorySeedCandidate, error) {
	since := float64(time.Now().AddDate(0, 0, -memorySeedWindowDays).Unix())
	var out []memorySeedCandidate

	// People: non-bot users with enough recent messages.
	rows, err := database.Query(`
		SELECT u.id, COALESCE(NULLIF(u.display_name, ''), NULLIF(u.real_name, ''), u.name), u.email
		FROM users u
		JOIN messages m ON m.user_id = u.id AND m.ts_unix >= ?
		WHERE u.is_bot = 0
		GROUP BY u.id
		HAVING COUNT(*) >= ?
		ORDER BY u.id`, since, minMessages)
	if err != nil {
		return nil, fmt.Errorf("listing seed people: %w", err)
	}
	out, err = scanSeedCandidates(rows, out, func(id, title, email string) memorySeedCandidate {
		c := memorySeedCandidate{title: title, aliases: []string{id}}
		if email != "" {
			c.aliases = append(c.aliases, email)
		}
		return c
	})
	if err != nil {
		return nil, err
	}

	// Channels: any channel with recent non-empty traffic.
	rows, err = database.Query(`
		SELECT c.id, c.name, ''
		FROM channels c
		WHERE EXISTS (
			SELECT 1 FROM messages m
			WHERE m.channel_id = c.id AND m.text != '' AND m.ts_unix >= ?)
		ORDER BY c.id`, since)
	if err != nil {
		return nil, fmt.Errorf("listing seed channels: %w", err)
	}
	out, err = scanSeedCandidates(rows, out, func(id, name, _ string) memorySeedCandidate {
		return memorySeedCandidate{title: "#" + name, aliases: []string{id}}
	})
	if err != nil {
		return nil, err
	}

	// Jira project keys (no activity window — few and stable).
	rows, err = database.Query(`SELECT project_key, '', '' FROM jira_issues GROUP BY project_key ORDER BY project_key`)
	if err != nil {
		return nil, fmt.Errorf("listing seed jira projects: %w", err)
	}
	return scanSeedCandidates(rows, out, func(key, _, _ string) memorySeedCandidate {
		return memorySeedCandidate{title: key, aliases: []string{key}}
	})
}

// scanSeedCandidates appends one candidate per three-column row.
func scanSeedCandidates(rows *sql.Rows, out []memorySeedCandidate, build func(a, b, c string) memorySeedCandidate) ([]memorySeedCandidate, error) {
	defer rows.Close()
	for rows.Next() {
		var a, b, c string
		if err := rows.Scan(&a, &b, &c); err != nil {
			return nil, fmt.Errorf("scanning seed candidate: %w", err)
		}
		out = append(out, build(a, b, c))
	}
	return out, rows.Err()
}
