-- Podcast episodes: the audio a feed attaches to a story, and where each
-- member is in it. Media is never stored; members' browsers play it from
-- the publisher. The entries columns are added by episodeColumns in
-- store.go, only where they are missing.

CREATE TABLE IF NOT EXISTS listening_positions(
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 entry_id INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
 position INTEGER NOT NULL CHECK(position BETWEEN 0 AND 360000),
 duration INTEGER NOT NULL DEFAULT 0 CHECK(duration BETWEEN 0 AND 360000),
 updated INTEGER NOT NULL,
 CHECK(duration=0 OR position<=duration),
 PRIMARY KEY(user_id,entry_id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS listening_recent ON listening_positions(user_id,updated DESC);
CREATE INDEX IF NOT EXISTS listening_entry ON listening_positions(entry_id);

CREATE TABLE IF NOT EXISTS listening_preferences(
 user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 speed INTEGER NOT NULL CHECK(speed IN (50,75,100,125,150,175,200))
);
