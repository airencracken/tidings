-- Schema 36: names a member follows, private to them.
--
-- Only the name is kept. Which stories have it is worked out when the member
-- looks, so that their corrections, mutes and sources always apply.
CREATE TABLE IF NOT EXISTS followed_names (
 id INTEGER PRIMARY KEY,
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 key TEXT NOT NULL CHECK(length(key) BETWEEN 1 AND 200),
 name TEXT NOT NULL CHECK(length(name) BETWEEN 1 AND 100),
 created INTEGER NOT NULL,
 UNIQUE(user_id, key)
);
-- Stories a member took out of a stack, private to them: answer 1 is a
-- different story about something related, 2 one with nothing to do with it.
-- The titles and openings are kept so that they can look their answers over
-- later and download them, and outlive the stories.
CREATE TABLE IF NOT EXISTS story_splits (
 id INTEGER PRIMARY KEY,
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 entry_id INTEGER REFERENCES entries(id) ON DELETE SET NULL,
 answer INTEGER NOT NULL CHECK(answer IN (1,2)),
 title TEXT NOT NULL CHECK(length(title)<=2000),
 opening TEXT NOT NULL CHECK(length(opening)<=1000),
 other_title TEXT NOT NULL CHECK(length(other_title)<=2000),
 other_opening TEXT NOT NULL CHECK(length(other_opening)<=1000),
 created INTEGER NOT NULL,
 UNIQUE(user_id, entry_id)
);
CREATE INDEX IF NOT EXISTS story_splits_entry ON story_splits(entry_id);
