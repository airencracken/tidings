-- Schema 25: requests to join, through comfylib's join package.
--
-- Somebody without an invitation can ask to join while an owner has turned
-- on "Let people ask to join". That makes a pending account: a users row
-- whose join_nonce is set. The users columns and the instance_options
-- switch and limits are added by joinUserColumns and joinOptionColumns in
-- store.go, only where they are missing. A pending account is never an
-- owner, and it can do nothing until an owner approves it: every query that
-- treats a user as an active member also asks for join_nonce IS NULL.

-- The owners' queue, the cap on waiting requests and expiry read pending
-- accounts by request time.
CREATE INDEX IF NOT EXISTS users_join_pending ON users(join_requested_at) WHERE join_nonce IS NOT NULL;

-- Behind the queries, the database itself refuses to give a pending account
-- a session, a reading token, a share link, a sent story or a morning
-- edition, whichever code path asks.
CREATE TRIGGER IF NOT EXISTS join_pending_no_session BEFORE INSERT ON sessions
WHEN EXISTS(SELECT 1 FROM users WHERE id=NEW.user_id AND join_nonce IS NOT NULL)
BEGIN
 SELECT RAISE(ABORT, 'a pending account cannot sign in');
END;
CREATE TRIGGER IF NOT EXISTS join_pending_no_reading_token BEFORE INSERT ON reading_tokens
WHEN EXISTS(SELECT 1 FROM users WHERE id=NEW.user_id AND join_nonce IS NOT NULL)
BEGIN
 SELECT RAISE(ABORT, 'a pending account cannot hold a reading token');
END;
CREATE TRIGGER IF NOT EXISTS join_pending_no_share_link BEFORE INSERT ON share_links
WHEN EXISTS(SELECT 1 FROM users WHERE id=NEW.user_id AND join_nonce IS NOT NULL)
BEGIN
 SELECT RAISE(ABORT, 'a pending account cannot share by link');
END;
CREATE TRIGGER IF NOT EXISTS join_pending_no_shared_story BEFORE INSERT ON shared_stories
WHEN EXISTS(SELECT 1 FROM users WHERE id IN (NEW.sender_id, NEW.recipient_id) AND join_nonce IS NOT NULL)
BEGIN
 SELECT RAISE(ABORT, 'a pending account cannot send or receive stories');
END;
CREATE TRIGGER IF NOT EXISTS join_pending_no_edition BEFORE INSERT ON morning_editions
WHEN EXISTS(SELECT 1 FROM users WHERE id=NEW.user_id AND join_nonce IS NOT NULL)
BEGIN
 SELECT RAISE(ABORT, 'a pending account has no morning edition');
END;
