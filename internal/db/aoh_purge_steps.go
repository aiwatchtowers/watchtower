package db

// aohPurgeSteps adds the always-on hub's journal rows of one account to a
// purge (PURGE-02): every handback_log row of the account, shipped or not,
// its rows in packed batches (handback_batch_rows: a packed seq then ships
// without them), its skipped-change and skipped-apply records, its safe watermarks and
// sticky void (handback_watermarks) and its handback_account_map
// entries, matched by account_source and account_id. Its entries in the
// packed seqs' account directories (handback_batch_directory) are not
// deleted but rewritten to a gone entry with no key: another row of the
// seq may still name the account (a team pulse entry), and the receiver
// removes such a reference only if the directory says the account is gone;
// the key, its identity, is what must not stay. Writers of
// handback_batch_directory: Pack inserts a seq's row, this step rewrites
// it, Prune deletes it; each in its own write transaction, so the purge
// either runs before Ship reads the directory (Ship sends the gone entry)
// or after (that seq is on the relay already, Task 19's purge).
// They run after the source's own steps, which never read them. A journal
// row of a purged account must not ship: the peer purges on its own signal,
// and a shipped row would bring the account's data back on apply.
func aohPurgeSteps(s *purgeSteps, source string, accountID int64) {
	s.del("aoh journal rows", "handback_log", `account_source = ? AND account_id = ?`, source, accountID)
	s.del("aoh packed batch rows", "handback_batch_rows", `account_source = ? AND account_id = ?`, source, accountID)
	s.del("aoh skipped changes", "handback_skipped", `account_source = ? AND account_id = ?`, source, accountID)
	s.del("aoh skipped applies", "handback_apply_skipped", `account_source = ? AND account_id = ?`, source, accountID)
	s.del("aoh account map", "handback_account_map", `account_source = ? AND account_id = ?`, source, accountID)
	s.del("aoh watermarks", "handback_watermarks", `account_source = ? AND account_id = ?`, source, accountID)
	s.goneInDirectories(source, accountID)
}

// goneInDirectories rewrites the account's entries in every packed seq's
// directory to {source, id, key: "", gone: true}, keeping their order and
// every other entry: the entries under its own id and the ones under a
// removed account's id that carried its key (via = the account, Pack's
// BatchAccount.Via; the entry keeps its own id and loses via). Its count form is the seqs still holding a live
// (keyed) entry of the account, so a repeat after a crash finds none.
func (s *purgeSteps) goneInDirectories(source string, accountID int64) {
	live := `EXISTS (SELECT 1 FROM json_each(handback_batch_directory.accounts) e
		WHERE json_extract(e.value, '$.source') = ?1
		  AND (json_extract(e.value, '$.id') = ?2 OR json_extract(e.value, '$.via') = ?2)
		  AND NOT COALESCE(json_extract(e.value, '$.gone'), 0))`
	*s = append(*s, PurgeStep{
		Name:  "aoh account directories",
		Table: "handback_batch_directory",
		SQL: `UPDATE handback_batch_directory SET accounts = (
			SELECT json_group_array(CASE
				WHEN json_extract(e.value, '$.source') = ?1
				  AND (json_extract(e.value, '$.id') = ?2 OR json_extract(e.value, '$.via') = ?2)
				THEN json_object('source', ?1, 'id', json_extract(e.value, '$.id'), 'key', '', 'gone', json('true'))
				ELSE json(e.value) END)
			FROM (SELECT value FROM json_each(handback_batch_directory.accounts) ORDER BY key) e)
			WHERE rowid IN (SELECT rowid FROM handback_batch_directory WHERE ` + live + ` LIMIT ?3)`,
		Count: `SELECT count(*) FROM handback_batch_directory WHERE ` + live,
		Args:  []any{source, accountID},
	})
}
