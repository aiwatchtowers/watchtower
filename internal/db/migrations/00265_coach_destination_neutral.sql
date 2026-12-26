-- +goose NO TRANSACTION
-- +goose Up
-- Harness modules (Task 8, spec 2026-12-13-harness-modules-design, Database
-- §5): coach_proposals.destination stops naming harnesses. Each harness-named
-- value becomes a neutral (destination, harness) pair — claude_md_user is
-- instructions_user + claude, repo_agents_md is instructions_repo + codex —
-- and the new nullable harness column is NULL for the destinations no
-- harness owns (session, procedure, chat, prompt_addition, pack_overlay,
-- repo_workflow). A CHECK keeps the two in step. The coach's LLM surface keeps
-- today's names: Go maps them to the pair before every write and back on
-- every read (coach.LegacyDestination / coach.LegacyName, through the codec
-- internal/db holds), so no prompt or tool changes.
--
-- SQLite cannot change a CHECK in place: the table is rebuilt in one
-- BEGIN … COMMIT (one goose statement), so a failure part-way leaves the
-- table and every row as they were and the next start runs it again.
-- Foreign keys are off around it (prompt_additions, skill_pack_overlays and
-- the table itself point at coach_proposals ids, which are kept).

PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

CREATE TABLE coach_proposals_new (
    id            INTEGER PRIMARY KEY,
    fingerprint   TEXT NOT NULL UNIQUE,
    kind          TEXT NOT NULL CHECK (kind IN ('add','cut','replace')),
    destination   TEXT NOT NULL CHECK (destination IN ('session','procedure','chat','prompt_addition','pack_overlay','repo_workflow',
                  'instructions_user','instructions_repo','skill_user','skill_repo','settings_allow','rules_allow')),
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
    context_value    REAL,                     -- the workbench-wide metric at the verdict
    harness          TEXT CHECK (harness IS NULL OR harness <> ''), -- the harness of a harness-specific destination
    CHECK ((harness IS NULL) = (destination IN ('session','procedure','chat','prompt_addition','pack_overlay','repo_workflow')))
);

INSERT INTO coach_proposals_new (id, fingerprint, kind, workbench_id, prompt_id, title, why, metric,
        before_text, after_text, evidence, sources, status, reverts_id, created_at, decided_at,
        baseline, baseline_n, verdict, verdict_value, verdict_at, origin, skill, conversation_id,
        written_branch, measure_from, pr_url, revert_pr_url, signal, signal_arg, context_baseline, context_value, destination, harness)
    SELECT id, fingerprint, kind, workbench_id, prompt_id, title, why, metric,
        before_text, after_text, evidence, sources, status, reverts_id, created_at, decided_at,
        baseline, baseline_n, verdict, verdict_value, verdict_at, origin, skill, conversation_id,
        written_branch, measure_from, pr_url, revert_pr_url, signal, signal_arg, context_baseline, context_value,
        CASE destination
            WHEN 'claude_settings_allow' THEN 'settings_allow'
            WHEN 'claude_md_user' THEN 'instructions_user'
            WHEN 'claude_skill_user' THEN 'skill_user'
            WHEN 'codex_skill_user' THEN 'skill_user'
            WHEN 'codex_agents_md_user' THEN 'instructions_user'
            WHEN 'codex_rules_allow' THEN 'rules_allow'
            WHEN 'repo_claude_md' THEN 'instructions_repo'
            WHEN 'repo_agents_md' THEN 'instructions_repo'
            WHEN 'repo_claude_skill' THEN 'skill_repo'
            WHEN 'repo_codex_skill' THEN 'skill_repo'
            ELSE destination END,
        CASE destination
            WHEN 'claude_settings_allow' THEN 'claude'
            WHEN 'claude_md_user' THEN 'claude'
            WHEN 'claude_skill_user' THEN 'claude'
            WHEN 'codex_skill_user' THEN 'codex'
            WHEN 'codex_agents_md_user' THEN 'codex'
            WHEN 'codex_rules_allow' THEN 'codex'
            WHEN 'repo_claude_md' THEN 'claude'
            WHEN 'repo_agents_md' THEN 'codex'
            WHEN 'repo_claude_skill' THEN 'claude'
            WHEN 'repo_codex_skill' THEN 'codex'
            END
    FROM coach_proposals;
DROP TABLE coach_proposals;
ALTER TABLE coach_proposals_new RENAME TO coach_proposals;

CREATE TEMP TABLE coach_neutral_fk_guard (n INTEGER NOT NULL CHECK (n = 0));
INSERT INTO coach_neutral_fk_guard SELECT count(*) FROM pragma_foreign_key_check('coach_proposals');
INSERT INTO coach_neutral_fk_guard SELECT count(*) FROM pragma_foreign_key_check('prompt_additions');
INSERT INTO coach_neutral_fk_guard SELECT count(*) FROM pragma_foreign_key_check('skill_pack_overlays');
DROP TABLE coach_neutral_fk_guard;

CREATE INDEX coach_proposals_conversation ON coach_proposals(conversation_id);

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;

-- +goose Down
-- Back to today's names. A pair today's names cannot spell (a harness other
-- than claude and codex) is dropped; what points at it is set NULL first,
-- since the foreign keys' ON DELETE rules do not run while they are off.
PRAGMA foreign_keys = OFF;
-- +goose StatementBegin
BEGIN IMMEDIATE;

CREATE TEMP TABLE coach_neutral_dropped AS SELECT id FROM coach_proposals
    WHERE NOT (harness IS NULL
       OR (destination = 'settings_allow' AND harness = 'claude')
       OR (destination = 'instructions_user' AND harness = 'claude')
       OR (destination = 'skill_user' AND harness = 'claude')
       OR (destination = 'skill_user' AND harness = 'codex')
       OR (destination = 'instructions_user' AND harness = 'codex')
       OR (destination = 'rules_allow' AND harness = 'codex')
       OR (destination = 'instructions_repo' AND harness = 'claude')
       OR (destination = 'instructions_repo' AND harness = 'codex')
       OR (destination = 'skill_repo' AND harness = 'claude')
       OR (destination = 'skill_repo' AND harness = 'codex'));
UPDATE prompt_additions SET proposal_id = NULL WHERE proposal_id IN (SELECT id FROM coach_neutral_dropped);
UPDATE skill_pack_overlays SET proposal_id = NULL WHERE proposal_id IN (SELECT id FROM coach_neutral_dropped);
UPDATE coach_proposals SET reverts_id = NULL WHERE reverts_id IN (SELECT id FROM coach_neutral_dropped);
DROP TABLE coach_neutral_dropped;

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

INSERT INTO coach_proposals_new (id, fingerprint, kind, workbench_id, prompt_id, title, why, metric,
        before_text, after_text, evidence, sources, status, reverts_id, created_at, decided_at,
        baseline, baseline_n, verdict, verdict_value, verdict_at, origin, skill, conversation_id,
        written_branch, measure_from, pr_url, revert_pr_url, signal, signal_arg, context_baseline, context_value, destination)
    SELECT id, fingerprint, kind, workbench_id, prompt_id, title, why, metric,
        before_text, after_text, evidence, sources, status, reverts_id, created_at, decided_at,
        baseline, baseline_n, verdict, verdict_value, verdict_at, origin, skill, conversation_id,
        written_branch, measure_from, pr_url, revert_pr_url, signal, signal_arg, context_baseline, context_value,
        CASE
            WHEN destination = 'settings_allow' AND harness = 'claude' THEN 'claude_settings_allow'
            WHEN destination = 'instructions_user' AND harness = 'claude' THEN 'claude_md_user'
            WHEN destination = 'skill_user' AND harness = 'claude' THEN 'claude_skill_user'
            WHEN destination = 'skill_user' AND harness = 'codex' THEN 'codex_skill_user'
            WHEN destination = 'instructions_user' AND harness = 'codex' THEN 'codex_agents_md_user'
            WHEN destination = 'rules_allow' AND harness = 'codex' THEN 'codex_rules_allow'
            WHEN destination = 'instructions_repo' AND harness = 'claude' THEN 'repo_claude_md'
            WHEN destination = 'instructions_repo' AND harness = 'codex' THEN 'repo_agents_md'
            WHEN destination = 'skill_repo' AND harness = 'claude' THEN 'repo_claude_skill'
            WHEN destination = 'skill_repo' AND harness = 'codex' THEN 'repo_codex_skill'
            ELSE destination END
    FROM coach_proposals
    WHERE harness IS NULL
       OR (destination = 'settings_allow' AND harness = 'claude')
       OR (destination = 'instructions_user' AND harness = 'claude')
       OR (destination = 'skill_user' AND harness = 'claude')
       OR (destination = 'skill_user' AND harness = 'codex')
       OR (destination = 'instructions_user' AND harness = 'codex')
       OR (destination = 'rules_allow' AND harness = 'codex')
       OR (destination = 'instructions_repo' AND harness = 'claude')
       OR (destination = 'instructions_repo' AND harness = 'codex')
       OR (destination = 'skill_repo' AND harness = 'claude')
       OR (destination = 'skill_repo' AND harness = 'codex');
DROP TABLE coach_proposals;
ALTER TABLE coach_proposals_new RENAME TO coach_proposals;

CREATE INDEX coach_proposals_conversation ON coach_proposals(conversation_id);

COMMIT;
-- +goose StatementEnd
PRAGMA foreign_keys = ON;
