-- Schema 24: share a story by link with somebody who has no account.
--
-- A link shows one story through comfylib's sharelink package. Only the
-- SHA-256 digest of its token is kept; the 12-character lookup prefix is
-- stored in the clear to tell links apart in the lists. include lists the
-- sharer's highlight ids ("h:12"), space separated, that the visitor sees.
-- Times are Unix seconds. Deleting the story or the member deletes the link.
CREATE TABLE IF NOT EXISTS share_links (
 id INTEGER PRIMARY KEY,
 entry_id INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 prefix TEXT NOT NULL UNIQUE CHECK(length(prefix)=12 AND prefix NOT GLOB '*[^0-9a-z]*'),
 digest TEXT NOT NULL UNIQUE CHECK(length(digest)=64 AND digest NOT GLOB '*[^0-9a-f]*'),
 note TEXT NOT NULL DEFAULT '' CHECK(length(note)<=500),
 include TEXT NOT NULL DEFAULT '' CHECK(length(include)<=2100),
 created_at INTEGER NOT NULL CHECK(created_at>0),
 expires_at INTEGER NOT NULL CHECK(expires_at>created_at),
 revoked_at INTEGER CHECK(revoked_at IS NULL OR revoked_at>=created_at)
);
CREATE INDEX IF NOT EXISTS share_links_user ON share_links(user_id,created_at DESC);
CREATE INDEX IF NOT EXISTS share_links_entry ON share_links(entry_id,created_at DESC);

-- Suspending a member ends their working links for good, in the same
-- transaction as the suspension, as reading tokens end. Reinstating the
-- member does not bring them back. Unlike reading tokens, an ordinary
-- password change keeps share links: they are stories the member chose to
-- publish, not credentials. Recovering an account with "tidings
-- set-password" revokes them in Store.ResetPassword, and a member can
-- revoke all their own links at once from Your share links.
CREATE TRIGGER IF NOT EXISTS share_links_suspended AFTER UPDATE OF suspended ON users
WHEN NEW.suspended=1 AND OLD.suspended IS NOT NEW.suspended
BEGIN
 UPDATE share_links SET revoked_at=max(unixepoch(),created_at)
  WHERE user_id=NEW.id AND revoked_at IS NULL AND expires_at>unixepoch();
END;

-- The owner's switch for sharing outside the household is the
-- instance_options column outside_sharing, added by shareLinkColumns in
-- store.go only where it is missing.
