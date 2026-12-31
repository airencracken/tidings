-- Schema 37: what a member told Worth a look, private to them.
--
-- kind "less" means less like this story, "skip" only this story, and
-- "source" nothing from this source on that page. key is the story's or the
-- source's address. title and opening keep the story's words, so that stories
-- like it can be told once it is gone and the member can look their choices
-- over. None of this touches what is read, skipped or followed.
CREATE TABLE IF NOT EXISTS look_choices (
 id INTEGER PRIMARY KEY,
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 kind TEXT NOT NULL CHECK(kind IN ('less','skip','source')),
 key TEXT NOT NULL CHECK(length(key) BETWEEN 1 AND 2048),
 title TEXT NOT NULL CHECK(length(title)<=500),
 opening TEXT NOT NULL CHECK(length(opening)<=1000),
 source TEXT NOT NULL CHECK(length(source)<=200),
 source_key TEXT NOT NULL CHECK(length(source_key)<=2048),
 created INTEGER NOT NULL,
 UNIQUE(user_id, kind, key)
);
