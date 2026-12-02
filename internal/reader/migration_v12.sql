DROP TRIGGER IF EXISTS story_variants_same_source;
CREATE TRIGGER IF NOT EXISTS story_variants_flat_group BEFORE INSERT ON story_variants
WHEN EXISTS (SELECT 1 FROM story_variants WHERE entry_id=NEW.anchor_id OR anchor_id=NEW.entry_id)
OR NOT EXISTS (
    SELECT 1 FROM entries member CROSS JOIN entries anchor
    WHERE member.id=NEW.entry_id AND anchor.id=NEW.anchor_id
      AND member.import_owner IS NULL AND anchor.import_owner IS NULL
)
BEGIN
    SELECT RAISE(ABORT,'story groups require public entries and a single anchor');
END;
