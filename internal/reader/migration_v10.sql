CREATE TABLE IF NOT EXISTS story_variants (
    entry_id INTEGER PRIMARY KEY REFERENCES entries(id) ON DELETE CASCADE,
    anchor_id INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
    CHECK (entry_id <> anchor_id)
);
CREATE INDEX IF NOT EXISTS story_variants_anchor ON story_variants(anchor_id);
CREATE INDEX IF NOT EXISTS entries_source_date ON entries(feed_id,published DESC,id DESC);

CREATE TRIGGER IF NOT EXISTS story_variants_same_source BEFORE INSERT ON story_variants
WHEN EXISTS (SELECT 1 FROM story_variants WHERE entry_id=NEW.anchor_id OR anchor_id=NEW.entry_id)
OR NOT EXISTS (
    SELECT 1 FROM entries member JOIN entries anchor ON anchor.feed_id=member.feed_id
    WHERE member.id=NEW.entry_id AND anchor.id=NEW.anchor_id
      AND member.import_owner IS NULL AND anchor.import_owner IS NULL
)
BEGIN
    SELECT RAISE(ABORT,'story versions must be published by the same source');
END;

CREATE TRIGGER IF NOT EXISTS story_variants_immutable BEFORE UPDATE ON story_variants
BEGIN
    SELECT RAISE(ABORT,'replace story versions to change their group');
END;
