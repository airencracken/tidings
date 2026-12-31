-- Schema 38: abbreviations stories spell out, and the words that give a muted
-- topic away.
--
-- abbreviations keeps "electric vehicle (EV)" per source, so what a member
-- learns can only come from sources they follow. seen is the last story it
-- was in. known_abbreviations is what each member's sources agree on, worked
-- out from it, with words and phrase for the full name.
CREATE TABLE IF NOT EXISTS abbreviations (
 feed_id INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
 short TEXT NOT NULL CHECK(length(short) BETWEEN 2 AND 8),
 words TEXT NOT NULL CHECK(length(words) BETWEEN 3 AND 100),
 phrase TEXT NOT NULL CHECK(length(phrase) BETWEEN 3 AND 100),
 seen INTEGER NOT NULL CHECK(seen>=0),
 PRIMARY KEY(feed_id,short,words)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS known_abbreviations (
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 short TEXT NOT NULL CHECK(length(short) BETWEEN 2 AND 8),
 words TEXT NOT NULL CHECK(length(words) BETWEEN 3 AND 100),
 phrase TEXT NOT NULL CHECK(length(phrase) BETWEEN 3 AND 100),
 PRIMARY KEY(user_id,short)
) WITHOUT ROWID;
-- Stories hidden because they seem to be about a muted topic, with the words
-- that gave them away, and the ones a member brought back for good. Both are
-- private to the member.
CREATE TABLE IF NOT EXISTS muted_guesses (
 user_id INTEGER NOT NULL,
 topic TEXT NOT NULL,
 entry_id INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
 words TEXT NOT NULL CHECK(length(words)<=1024 AND json_valid(words)),
 PRIMARY KEY(user_id,entry_id,topic),
 FOREIGN KEY(user_id,topic) REFERENCES muted_topics(user_id,topic) ON DELETE CASCADE
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS muted_guesses_entry ON muted_guesses(entry_id);
CREATE INDEX IF NOT EXISTS muted_guesses_topic ON muted_guesses(user_id,topic);
CREATE TABLE IF NOT EXISTS muted_returns (
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 entry_id INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
 PRIMARY KEY(user_id,entry_id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS muted_returns_entry ON muted_returns(entry_id);
