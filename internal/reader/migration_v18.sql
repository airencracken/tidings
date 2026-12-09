CREATE TABLE IF NOT EXISTS followed_stories (
  id INTEGER PRIMARY KEY,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  seed_id INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  starts INTEGER NOT NULL,
  ends INTEGER NOT NULL CHECK(ends > starts),
  UNIQUE(user_id,seed_id)
);
CREATE INDEX IF NOT EXISTS followed_stories_expiry ON followed_stories(ends);
CREATE INDEX IF NOT EXISTS followed_stories_seed ON followed_stories(seed_id);

CREATE TABLE IF NOT EXISTS followed_story_articles (
  follow_id INTEGER NOT NULL REFERENCES followed_stories(id) ON DELETE CASCADE,
  entry_id INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK(kind IN ('version','update')),
  hidden INTEGER NOT NULL DEFAULT 0 CHECK(hidden IN (0,1)),
  PRIMARY KEY(follow_id,entry_id)
) WITHOUT ROWID;
