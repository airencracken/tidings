CREATE TABLE IF NOT EXISTS story_topics (
 entry_id INTEGER PRIMARY KEY REFERENCES entries(id) ON DELETE CASCADE,
 labels TEXT NOT NULL CHECK(length(labels)<=8192 AND json_valid(labels)
  AND json_type(labels)='array' AND json_array_length(labels) BETWEEN 1 AND 16)
);
CREATE TABLE IF NOT EXISTS muted_topics (
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 topic TEXT NOT NULL CHECK(length(topic) BETWEEN 1 AND 200),
 phrase TEXT NOT NULL CHECK(length(phrase) BETWEEN 1 AND 200),
 PRIMARY KEY(user_id,topic)
);
-- Let the next scheduled poll collect labels from existing feed entries.
UPDATE feeds SET etag='',modified='' WHERE etag<>'' OR modified<>'';
