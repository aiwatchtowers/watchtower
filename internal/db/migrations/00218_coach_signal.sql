-- +goose NO TRANSACTION
-- +goose Up
-- Coach v2 phase A (#2594, plan docs/superpowers/plans/2026-12-03-coach-v2-phase-a.md
-- Task 2).
--
-- coach_proposals gains signal (the per-session signal an edit targets:
-- repeat_runs, fail_streaks, serial_subagents, owner_wait, compactions,
-- repeat_reads, denied, interrupts, spec_findings or none; '' = a row filed
-- before v2), signal_arg (denied: a shell verb or tool name; '' otherwise),
-- context_baseline and context_value (the workbench-wide metric at Accept and
-- at the verdict, kept beside the signal; NULL before v2). The verdict CHECK
-- gains not_measured (the coach cannot count this edit).
--
-- SQLite cannot change a CHECK in place: coach_proposals is rebuilt with every
-- row and its id. It is the parent of prompt_additions.proposal_id,
-- skill_pack_overlays.proposal_id and its own reverts_id (all ON DELETE SET
-- NULL), so foreign keys are OFF around the dance: the DROP must not null
-- those links. Ids are kept, so nothing is re-pointed; a temp-table CHECK over
-- pragma_foreign_key_check aborts the block if a link would dangle. The
-- pragma cannot change inside a transaction, so it stays outside the explicit
-- BEGIN … COMMIT that makes the rebuild one unit: a failure part-way leaves
-- the table as it was. The transaction is one goose statement (StatementBegin
-- … StatementEnd, run as one multi-statement exec): the driver discards a
-- connection left inside a transaction between execs
-- (internal/sqlcipher/wt_session.go), which rolls it back.
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

CREATE TABLE coach_proposals_new (
    id            INTEGER PRIMARY KEY,
    fingerprint   TEXT NOT NULL UNIQUE,
    kind          TEXT NOT NULL CHECK (kind IN ('add','cut','replace')),
    destination   TEXT NOT NULL CHECK (destination IN ('session','procedure','chat','prompt_addition','claude_settings_allow','claude_md_user',
                  'claude_skill_user','codex_skill_user','pack_overlay','codex_agents_md_user','codex_rules_allow',
                  'repo_claude_md','repo_agents_md','repo_claude_skill','repo_codex_skill','repo_workflow')),
    workbench_id  INTEGER REFERENCES projects(id) ON DELETE CASCADE, -- NULL = global
    prompt_id     TEXT NOT NULL DEFAULT '',
    title         TEXT NOT NULL,
    why           TEXT NOT NULL,
    metric        TEXT NOT NULL CHECK (metric IN ('corrections','task_cost','owner_loop','review_findings')),
    before_text   TEXT NOT NULL DEFAULT '', -- the whole destination text before
    after_text    TEXT NOT NULL DEFAULT '', -- the whole destination text after
    evidence      TEXT NOT NULL DEFAULT '[]', -- JSON [{kind,ref}]
    sources       INTEGER NOT NULL,         -- distinct sources, recomputed in Go
    status        TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','accepted','declined','superseded','rolled_back')),
    reverts_id    INTEGER REFERENCES coach_proposals(id) ON DELETE SET NULL, -- a cut of an earlier no-effect edit
    created_at    TEXT NOT NULL,
    decided_at    TEXT NOT NULL DEFAULT '',
    baseline      REAL,
    baseline_n    INTEGER NOT NULL DEFAULT 0,
    verdict       TEXT NOT NULL DEFAULT '' CHECK (verdict IN ('','works','no_effect','too_little_data','not_measured')),
    verdict_value REAL,
    verdict_at    TEXT NOT NULL DEFAULT '',
    origin          TEXT NOT NULL DEFAULT 'weekly' CHECK (origin IN ('weekly','chat')),
    skill           TEXT NOT NULL DEFAULT '',
    conversation_id INTEGER REFERENCES chat_conversations(id) ON DELETE SET NULL,
    written_branch  TEXT NOT NULL DEFAULT '',
    measure_from    TEXT,
    pr_url          TEXT NOT NULL DEFAULT '',
    revert_pr_url   TEXT NOT NULL DEFAULT '',
    signal           TEXT NOT NULL DEFAULT '', -- the per-signal measure the edit targets ('' = before v2)
    signal_arg       TEXT NOT NULL DEFAULT '', -- the signal's argument (denied: a shell verb or tool name)
    context_baseline REAL,                     -- the workbench-wide metric at Accept (NULL = before v2)
    context_value    REAL                      -- the workbench-wide metric at the verdict
);

INSERT INTO coach_proposals_new (id, fingerprint, kind, destination, workbench_id, prompt_id, title, why, metric,
        before_text, after_text, evidence, sources, status, reverts_id, created_at, decided_at,
        baseline, baseline_n, verdict, verdict_value, verdict_at, origin, skill, conversation_id,
        written_branch, measure_from, pr_url, revert_pr_url)
    SELECT id, fingerprint, kind, destination, workbench_id, prompt_id, title, why, metric,
        before_text, after_text, evidence, sources, status, reverts_id, created_at, decided_at,
        baseline, baseline_n, verdict, verdict_value, verdict_at, origin, skill, conversation_id,
        written_branch, measure_from, pr_url, revert_pr_url
    FROM coach_proposals;
DROP TABLE coach_proposals;
ALTER TABLE coach_proposals_new RENAME TO coach_proposals;

CREATE TEMP TABLE coach_signal_fk_guard (n INTEGER NOT NULL CHECK (n = 0));
INSERT INTO coach_signal_fk_guard SELECT count(*) FROM pragma_foreign_key_check('coach_proposals');
INSERT INTO coach_signal_fk_guard SELECT count(*) FROM pragma_foreign_key_check('prompt_additions');
INSERT INTO coach_signal_fk_guard SELECT count(*) FROM pragma_foreign_key_check('skill_pack_overlays');
DROP TABLE coach_signal_fk_guard;

CREATE INDEX coach_proposals_conversation ON coach_proposals(conversation_id);

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;

-- +goose Down
-- Back to the 00208 table: the four columns are dropped, and a not_measured
-- verdict (unknown to the old CHECK) goes back to no verdict. A v2 row
-- (signal set) measured baseline, baseline_n and verdict_value on its signal;
-- the old table reads them as the workbench metric, so baseline and
-- verdict_value take the context values and baseline_n becomes 0 (no count
-- of the metric was kept). A works / no_effect verdict is re-derived from the
-- context values with the judge's rule (0.9 mirrors judgeImprovement, 0.10;
-- an unknown or non-positive baseline or an unknown value is too_little_data
-- with no value), so the old judge never treats a signal verdict as final on
-- the metric; verdict_at is kept, and it is not cleared, which would let the
-- old judge re-judge and cut. '' and too_little_data stay. Pre-v2 rows are
-- copied as they are.
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

CREATE TABLE coach_proposals_new (
    id            INTEGER PRIMARY KEY,
    fingerprint   TEXT NOT NULL UNIQUE,
    kind          TEXT NOT NULL CHECK (kind IN ('add','cut','replace')),
    destination   TEXT NOT NULL CHECK (destination IN ('session','procedure','chat','prompt_addition','claude_settings_allow','claude_md_user',
                  'claude_skill_user','codex_skill_user','pack_overlay','codex_agents_md_user','codex_rules_allow',
                  'repo_claude_md','repo_agents_md','repo_claude_skill','repo_codex_skill','repo_workflow')),
    workbench_id  INTEGER REFERENCES projects(id) ON DELETE CASCADE, -- NULL = global
    prompt_id     TEXT NOT NULL DEFAULT '',
    title         TEXT NOT NULL,
    why           TEXT NOT NULL,
    metric        TEXT NOT NULL CHECK (metric IN ('corrections','task_cost','owner_loop','review_findings')),
    before_text   TEXT NOT NULL DEFAULT '', -- the whole destination text before
    after_text    TEXT NOT NULL DEFAULT '', -- the whole destination text after
    evidence      TEXT NOT NULL DEFAULT '[]', -- JSON [{kind,ref}]
    sources       INTEGER NOT NULL,         -- distinct sources, recomputed in Go
    status        TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','accepted','declined','superseded','rolled_back')),
    reverts_id    INTEGER REFERENCES coach_proposals(id) ON DELETE SET NULL, -- a cut of an earlier no-effect edit
    created_at    TEXT NOT NULL,
    decided_at    TEXT NOT NULL DEFAULT '',
    baseline      REAL,
    baseline_n    INTEGER NOT NULL DEFAULT 0,
    verdict       TEXT NOT NULL DEFAULT '' CHECK (verdict IN ('','works','no_effect','too_little_data')),
    verdict_value REAL,
    verdict_at    TEXT NOT NULL DEFAULT '',
    origin          TEXT NOT NULL DEFAULT 'weekly' CHECK (origin IN ('weekly','chat')),
    skill           TEXT NOT NULL DEFAULT '',
    conversation_id INTEGER REFERENCES chat_conversations(id) ON DELETE SET NULL,
    written_branch  TEXT NOT NULL DEFAULT '',
    measure_from    TEXT,
    pr_url          TEXT NOT NULL DEFAULT '',
    revert_pr_url   TEXT NOT NULL DEFAULT ''
);

INSERT INTO coach_proposals_new (id, fingerprint, kind, destination, workbench_id, prompt_id, title, why, metric,
        before_text, after_text, evidence, sources, status, reverts_id, created_at, decided_at,
        baseline, baseline_n, verdict, verdict_value, verdict_at, origin, skill, conversation_id,
        written_branch, measure_from, pr_url, revert_pr_url)
    SELECT id, fingerprint, kind, destination, workbench_id, prompt_id, title, why, metric,
        before_text, after_text, evidence, sources, status, reverts_id, created_at, decided_at,
        CASE WHEN signal <> '' THEN context_baseline ELSE baseline END,
        CASE WHEN signal <> '' THEN 0 ELSE baseline_n END,
        CASE
            WHEN verdict = 'not_measured' THEN ''
            WHEN signal = '' OR verdict NOT IN ('works','no_effect') THEN verdict
            WHEN context_baseline IS NULL OR context_baseline <= 0 OR context_value IS NULL THEN 'too_little_data'
            WHEN context_value <= context_baseline * 0.9 THEN 'works' -- 0.9 = 1 - judgeImprovement (0.10)
            ELSE 'no_effect'
        END,
        CASE
            WHEN verdict = 'not_measured' THEN NULL
            WHEN signal = '' THEN verdict_value
            WHEN verdict IN ('works','no_effect')
                AND (context_baseline IS NULL OR context_baseline <= 0 OR context_value IS NULL) THEN NULL
            ELSE context_value
        END,
        CASE verdict WHEN 'not_measured' THEN '' ELSE verdict_at END, origin, skill, conversation_id,
        written_branch, measure_from, pr_url, revert_pr_url
    FROM coach_proposals;
DROP TABLE coach_proposals;
ALTER TABLE coach_proposals_new RENAME TO coach_proposals;

CREATE TEMP TABLE coach_signal_fk_guard (n INTEGER NOT NULL CHECK (n = 0));
INSERT INTO coach_signal_fk_guard SELECT count(*) FROM pragma_foreign_key_check('coach_proposals');
INSERT INTO coach_signal_fk_guard SELECT count(*) FROM pragma_foreign_key_check('prompt_additions');
INSERT INTO coach_signal_fk_guard SELECT count(*) FROM pragma_foreign_key_check('skill_pack_overlays');
DROP TABLE coach_signal_fk_guard;

CREATE INDEX coach_proposals_conversation ON coach_proposals(conversation_id);

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;
