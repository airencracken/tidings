CREATE TABLE IF NOT EXISTS reading_options (
 user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 auto_fetch INTEGER NOT NULL CHECK(auto_fetch IN (0,1))
);
CREATE TABLE IF NOT EXISTS story_visits (
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 entry_id INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
 opened INTEGER NOT NULL,
 PRIMARY KEY(user_id, entry_id)
);
CREATE INDEX IF NOT EXISTS story_visits_recent ON story_visits(user_id, opened DESC);
