-- +goose Up
-- Words of the meeting transcripts as they are written, for the Meetings
-- tab's search (#274). transcripts_fts keeps porter stems, so a half-typed
-- "meetin" finds nothing there. Contentless: rowid = meeting_transcripts.id
-- and the text is stored nowhere twice. "ё" is indexed as "е".
-- M* keeps combining marks inside a word: split at them, one Hindi word is a
-- phrase, which detail=none refuses with an error.
-- owner-only: includes private recordings; no Go reader (MEETPRIV-02).
-- No IF NOT EXISTS: a leftover object fails the migration as a whole.
CREATE VIRTUAL TABLE transcripts_prefix_fts USING fts5(
    text, content='', contentless_delete=1, detail=none,
    tokenize="unicode61 remove_diacritics 2 categories 'L* N* Co M*'"
);

-- +goose StatementBegin
CREATE TRIGGER meeting_transcripts_prefix_ai AFTER INSERT ON meeting_transcripts
WHEN NEW.transcript_text != ''
BEGIN
    DELETE FROM transcripts_prefix_fts WHERE rowid = NEW.id;
    INSERT INTO transcripts_prefix_fts(rowid, text)
    VALUES (NEW.id, replace(replace(NEW.transcript_text, 'ё', 'е'), 'Ё', 'Е'));
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER meeting_transcripts_prefix_ad AFTER DELETE ON meeting_transcripts
BEGIN
    DELETE FROM transcripts_prefix_fts WHERE rowid = OLD.id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER meeting_transcripts_prefix_au AFTER UPDATE OF transcript_text ON meeting_transcripts
WHEN OLD.transcript_text != NEW.transcript_text
BEGIN
    DELETE FROM transcripts_prefix_fts WHERE rowid = OLD.id;
    INSERT INTO transcripts_prefix_fts(rowid, text)
    SELECT NEW.id, replace(replace(NEW.transcript_text, 'ё', 'е'), 'Ё', 'Е')
    WHERE NEW.transcript_text != '';
END;
-- +goose StatementEnd

INSERT INTO transcripts_prefix_fts(rowid, text)
SELECT id, replace(replace(transcript_text, 'ё', 'е'), 'Ё', 'Е')
FROM meeting_transcripts WHERE transcript_text != '';

-- +goose Down
DROP TRIGGER IF EXISTS meeting_transcripts_prefix_au;
DROP TRIGGER IF EXISTS meeting_transcripts_prefix_ad;
DROP TRIGGER IF EXISTS meeting_transcripts_prefix_ai;
DROP TABLE IF EXISTS transcripts_prefix_fts;
