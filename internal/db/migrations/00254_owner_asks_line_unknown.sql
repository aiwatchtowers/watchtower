-- +goose Up
-- owner_asks.line_unknown (#3436, spec
-- docs/superpowers/specs/2026-12-21-native-session-delivery-design.md):
-- 1 when the answer line went to the session natively and the session never
-- confirmed it (it may have arrived). Writer: the answerer (askanswer), set
-- once and only on an ask still 'answered'; nothing clears it. Read by the
-- hub's owner_ask record. 00250/00251 are taken by another branch.
ALTER TABLE owner_asks ADD COLUMN line_unknown INTEGER NOT NULL DEFAULT 0 CHECK (line_unknown IN (0,1));

-- +goose Down
ALTER TABLE owner_asks DROP COLUMN line_unknown;
