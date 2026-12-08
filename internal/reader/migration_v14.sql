CREATE TABLE IF NOT EXISTS reading_tokens (
 user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 digest TEXT NOT NULL UNIQUE CHECK (length(digest)=64 AND digest NOT GLOB '*[^0-9a-f]*')
);
CREATE TRIGGER IF NOT EXISTS reading_token_invalidated AFTER UPDATE OF password,suspended ON users
WHEN OLD.password IS NOT NEW.password OR OLD.suspended IS NOT NEW.suspended
BEGIN
 DELETE FROM reading_tokens WHERE user_id=NEW.id;
END;
