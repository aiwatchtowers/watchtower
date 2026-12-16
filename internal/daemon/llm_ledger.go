package daemon

import (
	"context"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/llmusage"
)

const (
	// llmLedgerRetention is how long llm_calls rows are kept.
	llmLedgerRetention = 90 * 24 * time.Hour
	// llmLedgerPruneEvery is how often the ledger is pruned.
	llmLedgerPruneEvery = 24 * time.Hour
)

// phaseLLMLedger moves the LLM calls other processes spooled into llm_calls
// — the workspace spool, then the setup spool of the calls made before any
// config existed (claimed by the first workspace's daemon to import it; the
// rename under the spool lock gives each line to exactly one workspace) —
// then, once per local day, rolls the finished days into llm_daily, and once
// a day deletes the rows past the retention. The prune runs only after
// today's rollup succeeded, so no call leaves the ledger before its day is
// kept (AGENTLOG-08); a failed rollup skips the prune and is retried next
// cycle. Errors are logged; the cycle goes on.
func (d *Daemon) phaseLLMLedger(ctx context.Context) {
	if d.db == nil || ctx.Err() != nil {
		return
	}
	d.importLLMSpool("workspace", llmusage.SpoolPath(d.config.WorkspaceDir()))
	if root, err := config.DataRoot(); err != nil {
		d.logger.Printf("llm ledger: setup spool: %v", err)
	} else {
		d.importLLMSpool("setup", llmusage.SpoolPath(root))
	}

	now, loc := time.Now(), d.loc
	if d.llmNow != nil {
		now = d.llmNow()
	}
	if loc == nil {
		loc = time.Local
	}
	today := now.In(loc).Format("2006-01-02")
	if d.llmRolledDay != today {
		if err := d.db.RollupLLMDaily(ctx, now, loc); err != nil {
			d.logger.Printf("llm ledger: daily rollup (prune skipped): %v", err)
			return
		}
		d.llmRolledDay = today
	}

	if !d.lastLLMPrune.IsZero() && now.Sub(d.lastLLMPrune) < llmLedgerPruneEvery {
		return
	}
	d.lastLLMPrune = now
	// Never cut into the rollup's window: across a DST change, 90 × 24 h can
	// reach past local midnight of its first day.
	before := now.Add(-llmLedgerRetention)
	if from := db.LLMDailyFrom(now, loc); before.After(from) {
		before = from
	}
	n, err := d.db.PruneLLMCalls(before)
	if err != nil {
		d.logger.Printf("llm ledger: prune: %v", err)
		return
	}
	if n > 0 {
		d.logger.Printf("llm ledger: pruned %d calls older than 90 days", n)
	}
}

func (d *Daemon) importLLMSpool(which, path string) {
	n, err := d.db.ImportLLMSpool(path)
	if err != nil {
		d.logger.Printf("llm ledger: importing the %s spool: %v", which, err)
		return
	}
	if n > 0 {
		d.logger.Printf("llm ledger: imported %d calls from the %s spool", n, which)
	}
}
