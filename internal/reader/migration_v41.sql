-- Schema 41: share links that let people join.
--
-- A link that lets people join straight away has one invitation for each
-- place, in invites.share_link_id (added by inviteLinkColumns in store.go
-- only where it is missing). They end with the link: when it is revoked,
-- which suspending its maker does too, and when it is deleted.
CREATE INDEX IF NOT EXISTS invites_share_link ON invites(share_link_id) WHERE share_link_id IS NOT NULL;
CREATE TRIGGER IF NOT EXISTS share_link_places_end AFTER UPDATE OF revoked_at ON share_links
WHEN NEW.revoked_at IS NOT NULL AND OLD.revoked_at IS NULL
BEGIN
 UPDATE invites SET revoked=1 WHERE share_link_id=NEW.id AND used=0;
END;
