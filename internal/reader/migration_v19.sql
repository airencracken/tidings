-- A member can pass a story to other members of the same installation.
-- The row is the recipient's only access to a story from a source they do
-- not follow, and it grants access to that single entry.
CREATE TABLE IF NOT EXISTS shared_stories (
 id INTEGER PRIMARY KEY,
 sender_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 recipient_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 entry_id INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
 note TEXT NOT NULL DEFAULT '' CHECK(length(note)<=500),
 sent INTEGER NOT NULL,
 opened INTEGER CHECK(opened IS NULL OR opened>=sent),
 dismissed INTEGER NOT NULL DEFAULT 0 CHECK(dismissed IN (0,1)),
 CHECK(sender_id<>recipient_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS shared_stories_active ON shared_stories(sender_id,recipient_id,entry_id) WHERE dismissed=0;
CREATE INDEX IF NOT EXISTS shared_stories_recipient ON shared_stories(recipient_id,dismissed,sent DESC);
CREATE INDEX IF NOT EXISTS shared_stories_sender ON shared_stories(sender_id,sent DESC);
CREATE INDEX IF NOT EXISTS shared_stories_entry ON shared_stories(entry_id);
-- Members receive stories unless they turn it off. No row means yes.
CREATE TABLE IF NOT EXISTS share_preferences (
 user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 accept INTEGER NOT NULL CHECK(accept IN (0,1))
);
