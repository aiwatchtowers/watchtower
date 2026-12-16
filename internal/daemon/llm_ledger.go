package daemon

import (
	"context"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/llmusage"
)

// llmLedgerPruneEvery is how often the ledger is pruned.
const llmLedgerPruneEvery = 24 * time.Hour

// phaseLLMLedger moves the LLM calls other processes spooled into llm_calls
// — the workspace spool, then the setup spool of the calls made before any
// config existed (claimed by the first workspace's daemon to import it; the
// rename under the spool lock gives each line to exactly one workspace) —
// then, once per local day, rolls every finished day still in the ledger
// into llm_daily, and once a day deletes the calls before local midnight of
// today − 89 days (db.LLMPruneCutoff). The prune runs only after today's
// rollup succeeded, so no call leaves the ledger before its day is kept
// (AGENTLOG-08); a failed rollup skips the prune and is retried next cycle.
// Errors are logged; the cycle goes on.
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
	before := db.LLMPruneCutoff(now, loc)
	n, err := d.db.PruneLLMCalls(before)
	if err != nil {
		d.logger.Printf("llm ledger: prune: %v", err)
		return
	}
	if n > 0 {
		d.logger.Printf("llm ledger: pruned %d calls before %s", n, before.In(loc).Format("2006-01-02"))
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
