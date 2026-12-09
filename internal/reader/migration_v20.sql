-- Private highlights on a member's reading copy. Each one is anchored by the
-- quoted words and a little surrounding text, so it survives re-renders and
-- is listed as not found, never dropped, if the article text changes.
CREATE TABLE IF NOT EXISTS highlights (
 id INTEGER PRIMARY KEY,
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 entry_id INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
 quote TEXT NOT NULL CHECK(length(quote) BETWEEN 1 AND 1000),
 prefix TEXT NOT NULL DEFAULT '' CHECK(length(prefix)<=64),
 suffix TEXT NOT NULL DEFAULT '' CHECK(length(suffix)<=64),
 note TEXT NOT NULL DEFAULT '' CHECK(length(note)<=1000),
 created INTEGER NOT NULL,
 updated INTEGER NOT NULL CHECK(updated>=created)
);
CREATE INDEX IF NOT EXISTS highlights_story ON highlights(user_id,entry_id,id);
CREATE INDEX IF NOT EXISTS highlights_recent ON highlights(user_id,updated DESC);
CREATE INDEX IF NOT EXISTS highlights_entry ON highlights(entry_id);
