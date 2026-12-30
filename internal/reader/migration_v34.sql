-- Schema 34: what members say about names in their stories.
--
-- Tidings finds names in stories by itself and keeps none of them. A row here
-- is one member's correction, private to them: what a name is (kind 1 person,
-- 2 organization, 3 place, 4 thing), that it is no name (0), or that it is
-- another way to write same_as. missed marks a name Tidings had not found.
-- sentence is where the member saw it, with the name at bytes start to stop,
-- so that they can look the corrections over later and download them.
CREATE TABLE IF NOT EXISTS name_fixes (
 id INTEGER PRIMARY KEY,
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 key TEXT NOT NULL CHECK(length(key) BETWEEN 1 AND 200),
 name TEXT NOT NULL CHECK(length(name) BETWEEN 1 AND 100),
 kind INTEGER NOT NULL CHECK(kind BETWEEN 0 AND 4),
 same_key TEXT NOT NULL DEFAULT '' CHECK(length(same_key) <= 200 AND same_key<>key),
 same_as TEXT NOT NULL DEFAULT '' CHECK(length(same_as) <= 100 AND (same_as='')=(same_key='')),
 missed INTEGER NOT NULL DEFAULT 0 CHECK(missed IN (0,1)),
 sentence TEXT NOT NULL DEFAULT '' CHECK(length(sentence) <= 600),
 start INTEGER NOT NULL DEFAULT 0 CHECK(start >= 0),
 stop INTEGER NOT NULL DEFAULT 0 CHECK(stop >= start AND stop <= 2400),
 created INTEGER NOT NULL,
 UNIQUE(user_id, key)
);
