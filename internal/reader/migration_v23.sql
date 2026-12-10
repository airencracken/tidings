-- Schema 23. Schema 22 belongs to the reading-token scopes change, which
-- merges first; every statement here is safe to run whether or not 22 ran.

-- The Saved and Skipped shelves start from the member's own marks instead
-- of walking every story by date.
CREATE INDEX IF NOT EXISTS states_saved ON states(user_id,entry_id) WHERE saved=1;
CREATE INDEX IF NOT EXISTS states_skipped ON states(user_id,entry_id) WHERE skipped=1;

-- Polite fetching adds feeds columns through feedFetchColumns in store.go,
-- only where they are missing.

-- Saved search: one searchable item per saved story (its title and the text
-- the member saved: their full-story copy, or the feed's text) and one per
-- highlight (its quote and note). The FTS5 index is contentless, so story
-- text is not stored twice; excerpts are cut from the original text.
-- Triggers keep both in step with saves, edits, copies and deletions.
CREATE TABLE IF NOT EXISTS saved_search_items (
 id INTEGER PRIMARY KEY,
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 entry_id INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
 highlight_id INTEGER NOT NULL DEFAULT 0 CHECK(highlight_id>=0),
 UNIQUE(user_id,entry_id,highlight_id)
);
CREATE INDEX IF NOT EXISTS saved_search_items_entry ON saved_search_items(entry_id);
CREATE INDEX IF NOT EXISTS saved_search_items_highlight ON saved_search_items(highlight_id) WHERE highlight_id<>0;
CREATE VIRTUAL TABLE IF NOT EXISTS saved_search USING fts5(title, body, quote, note, content='', contentless_delete=1, tokenize='unicode61 remove_diacritics 2');
CREATE VIEW IF NOT EXISTS saved_search_content AS
SELECT i.id AS id,
 CASE WHEN i.highlight_id=0 THEN e.title ELSE '' END AS title,
 CASE WHEN i.highlight_id=0 THEN coalesce(c.body,e.body) ELSE '' END AS body,
 coalesce(h.quote,'') AS quote, coalesce(h.note,'') AS note
FROM saved_search_items i JOIN entries e ON e.id=i.entry_id
LEFT JOIN article_copies c ON i.highlight_id=0 AND c.user_id=i.user_id AND c.entry_id=i.entry_id
LEFT JOIN highlights h ON h.id=i.highlight_id;

CREATE TRIGGER IF NOT EXISTS saved_search_item_added AFTER INSERT ON saved_search_items BEGIN
 INSERT INTO saved_search(rowid,title,body,quote,note) SELECT id,title,body,quote,note FROM saved_search_content WHERE id=NEW.id;
END;
CREATE TRIGGER IF NOT EXISTS saved_search_item_removed AFTER DELETE ON saved_search_items BEGIN
 DELETE FROM saved_search WHERE rowid=OLD.id;
END;
CREATE TRIGGER IF NOT EXISTS saved_search_item_moved AFTER UPDATE OF entry_id ON saved_search_items BEGIN
 DELETE FROM saved_search WHERE rowid=NEW.id;
 INSERT INTO saved_search(rowid,title,body,quote,note) SELECT id,title,body,quote,note FROM saved_search_content WHERE id=NEW.id;
END;

CREATE TRIGGER IF NOT EXISTS saved_search_state_added AFTER INSERT ON states WHEN NEW.saved=1 BEGIN
 INSERT OR IGNORE INTO saved_search_items(user_id,entry_id) VALUES(NEW.user_id,NEW.entry_id);
END;
CREATE TRIGGER IF NOT EXISTS saved_search_state_saved AFTER UPDATE OF saved ON states WHEN NEW.saved=1 AND OLD.saved=0 BEGIN
 INSERT OR IGNORE INTO saved_search_items(user_id,entry_id) VALUES(NEW.user_id,NEW.entry_id);
END;
CREATE TRIGGER IF NOT EXISTS saved_search_state_unsaved AFTER UPDATE OF saved ON states WHEN NEW.saved=0 AND OLD.saved=1 BEGIN
 DELETE FROM saved_search_items WHERE user_id=OLD.user_id AND entry_id=OLD.entry_id AND highlight_id=0;
END;
CREATE TRIGGER IF NOT EXISTS saved_search_state_removed AFTER DELETE ON states WHEN OLD.saved=1 BEGIN
 DELETE FROM saved_search_items WHERE user_id=OLD.user_id AND entry_id=OLD.entry_id AND highlight_id=0;
END;

CREATE TRIGGER IF NOT EXISTS saved_search_story_changed AFTER UPDATE OF title,body ON entries
WHEN OLD.title IS NOT NEW.title OR OLD.body IS NOT NEW.body BEGIN
 DELETE FROM saved_search WHERE rowid IN (SELECT id FROM saved_search_items WHERE entry_id=NEW.id AND highlight_id=0);
 INSERT INTO saved_search(rowid,title,body,quote,note) SELECT id,title,body,quote,note FROM saved_search_content
  WHERE id IN (SELECT id FROM saved_search_items WHERE entry_id=NEW.id AND highlight_id=0);
END;

CREATE TRIGGER IF NOT EXISTS saved_search_copy_added AFTER INSERT ON article_copies BEGIN
 DELETE FROM saved_search WHERE rowid IN (SELECT id FROM saved_search_items WHERE user_id=NEW.user_id AND entry_id=NEW.entry_id AND highlight_id=0);
 INSERT INTO saved_search(rowid,title,body,quote,note) SELECT id,title,body,quote,note FROM saved_search_content
  WHERE id IN (SELECT id FROM saved_search_items WHERE user_id=NEW.user_id AND entry_id=NEW.entry_id AND highlight_id=0);
END;
CREATE TRIGGER IF NOT EXISTS saved_search_copy_changed AFTER UPDATE ON article_copies BEGIN
 DELETE FROM saved_search WHERE rowid IN (SELECT id FROM saved_search_items WHERE user_id IN (OLD.user_id,NEW.user_id) AND entry_id IN (OLD.entry_id,NEW.entry_id) AND highlight_id=0);
 INSERT INTO saved_search(rowid,title,body,quote,note) SELECT id,title,body,quote,note FROM saved_search_content
  WHERE id IN (SELECT id FROM saved_search_items WHERE user_id IN (OLD.user_id,NEW.user_id) AND entry_id IN (OLD.entry_id,NEW.entry_id) AND highlight_id=0);
END;
CREATE TRIGGER IF NOT EXISTS saved_search_copy_removed AFTER DELETE ON article_copies BEGIN
 DELETE FROM saved_search WHERE rowid IN (SELECT id FROM saved_search_items WHERE user_id=OLD.user_id AND entry_id=OLD.entry_id AND highlight_id=0);
 INSERT INTO saved_search(rowid,title,body,quote,note) SELECT id,title,body,quote,note FROM saved_search_content
  WHERE id IN (SELECT id FROM saved_search_items WHERE user_id=OLD.user_id AND entry_id=OLD.entry_id AND highlight_id=0);
END;

CREATE TRIGGER IF NOT EXISTS saved_search_highlight_added AFTER INSERT ON highlights BEGIN
 INSERT OR IGNORE INTO saved_search_items(user_id,entry_id,highlight_id) VALUES(NEW.user_id,NEW.entry_id,NEW.id);
END;
CREATE TRIGGER IF NOT EXISTS saved_search_highlight_changed AFTER UPDATE OF quote,note ON highlights BEGIN
 DELETE FROM saved_search WHERE rowid IN (SELECT id FROM saved_search_items WHERE highlight_id=NEW.id);
 INSERT INTO saved_search(rowid,title,body,quote,note) SELECT id,title,body,quote,note FROM saved_search_content
  WHERE id IN (SELECT id FROM saved_search_items WHERE highlight_id=NEW.id);
END;
CREATE TRIGGER IF NOT EXISTS saved_search_highlight_moved AFTER UPDATE OF entry_id ON highlights BEGIN
 UPDATE OR IGNORE saved_search_items SET entry_id=NEW.entry_id WHERE highlight_id=NEW.id;
END;
CREATE TRIGGER IF NOT EXISTS saved_search_highlight_removed AFTER DELETE ON highlights BEGIN
 DELETE FROM saved_search_items WHERE highlight_id=OLD.id;
END;

INSERT OR IGNORE INTO saved_search_items(user_id,entry_id) SELECT user_id,entry_id FROM states WHERE saved=1;
INSERT OR IGNORE INTO saved_search_items(user_id,entry_id,highlight_id) SELECT user_id,entry_id,id FROM highlights;

-- Morning edition: an optional daily page of what arrived since the member's
-- last edition. start_minute is the local time, in the member's display time
-- zone, when a new edition starts. edition_start and window_from record the
-- edition last opened, so reopening it shows the same stories. Members draw
-- from every group they can see unless every_group is off, when the chosen
-- groups are listed in morning_edition_groups.
CREATE TABLE IF NOT EXISTS morning_editions (
 user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 enabled INTEGER NOT NULL DEFAULT 0 CHECK(enabled IN(0,1)),
 start_minute INTEGER NOT NULL DEFAULT 360 CHECK(start_minute BETWEEN 0 AND 1439),
 every_group INTEGER NOT NULL DEFAULT 1 CHECK(every_group IN(0,1)),
 edition_start INTEGER NOT NULL DEFAULT 0 CHECK(edition_start>=0),
 window_from INTEGER NOT NULL DEFAULT 0 CHECK(window_from>=0 AND window_from<=edition_start)
);
CREATE TABLE IF NOT EXISTS morning_edition_groups (
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 group_id INTEGER NOT NULL REFERENCES feed_groups(id) ON DELETE CASCADE,
 PRIMARY KEY(user_id,group_id)
);
CREATE INDEX IF NOT EXISTS morning_edition_groups_group ON morning_edition_groups(group_id);

-- Muted words: per member, hide stories whose title, and optionally feed
-- summary, contains a word or phrase, everywhere or only in chosen sources
-- and groups. words is the phrase normalised for whole-word matching.
CREATE TABLE IF NOT EXISTS muted_keywords (
 id INTEGER PRIMARY KEY,
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 phrase TEXT NOT NULL CHECK(length(phrase) BETWEEN 1 AND 240),
 words TEXT NOT NULL CHECK(length(words) BETWEEN 1 AND 240),
 in_summary INTEGER NOT NULL DEFAULT 0 CHECK(in_summary IN(0,1)),
 everywhere INTEGER NOT NULL DEFAULT 1 CHECK(everywhere IN(0,1)),
 UNIQUE(user_id,words)
);
CREATE TABLE IF NOT EXISTS muted_keyword_scopes (
 keyword_id INTEGER NOT NULL REFERENCES muted_keywords(id) ON DELETE CASCADE,
 feed_id INTEGER REFERENCES feeds(id) ON DELETE CASCADE,
 group_id INTEGER REFERENCES feed_groups(id) ON DELETE CASCADE,
 CHECK((feed_id IS NULL)<>(group_id IS NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS muted_keyword_scope_feeds ON muted_keyword_scopes(keyword_id,feed_id) WHERE feed_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS muted_keyword_scope_groups ON muted_keyword_scopes(keyword_id,group_id) WHERE group_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS muted_keyword_scope_feed ON muted_keyword_scopes(feed_id) WHERE feed_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS muted_keyword_scope_group ON muted_keyword_scopes(group_id) WHERE group_id IS NOT NULL;
