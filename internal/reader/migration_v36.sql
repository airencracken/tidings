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
