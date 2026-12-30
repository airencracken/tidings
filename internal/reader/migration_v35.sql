-- Schema 35: topics Tidings works out for stories that arrive without any.
--
-- They are kept apart from story_topics, which holds only what publishers
-- say. labels are the likely topics, and sure the few that are certain enough
-- to hide a story for a member who mutes them. net is which network said so,
-- so that a better one can go over the stories again. A row with no labels
-- marks a story that was read and fits no topic.
CREATE TABLE IF NOT EXISTS guessed_topics (
 entry_id INTEGER PRIMARY KEY REFERENCES entries(id) ON DELETE CASCADE,
 labels TEXT NOT NULL CHECK(length(labels)<=1024 AND json_valid(labels) AND json_type(labels)='array' AND json_array_length(labels)<=3),
 sure TEXT NOT NULL CHECK(length(sure)<=1024 AND json_valid(sure) AND json_type(sure)='array' AND json_array_length(sure)<=json_array_length(labels)),
 net INTEGER NOT NULL CHECK(net>0)
);
-- What a member says a story's topics are, private to them. It takes the
-- place of the guess everywhere for them. title and opening keep the words,
-- so that they can look the corrections over later and download them, and
-- outlive the story.
CREATE TABLE IF NOT EXISTS topic_fixes (
 id INTEGER PRIMARY KEY,
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 entry_id INTEGER REFERENCES entries(id) ON DELETE SET NULL,
 labels TEXT NOT NULL CHECK(length(labels)<=1024 AND json_valid(labels) AND json_type(labels)='array' AND json_array_length(labels)<=3),
 title TEXT NOT NULL CHECK(length(title)<=2000),
 opening TEXT NOT NULL CHECK(length(opening)<=1200),
 created INTEGER NOT NULL,
 UNIQUE(user_id, entry_id)
);
CREATE INDEX IF NOT EXISTS topic_fixes_entry ON topic_fixes(entry_id);
