CREATE TABLE IF NOT EXISTS source_keeps (
  user_id INTEGER NOT NULL,
  feed_id INTEGER NOT NULL,
  phrases TEXT NOT NULL CHECK(json_valid(phrases) AND json_type(phrases)='array' AND json_array_length(phrases) BETWEEN 0 AND 12),
  PRIMARY KEY(user_id, feed_id),
  FOREIGN KEY(user_id, feed_id) REFERENCES subscriptions(user_id, feed_id) ON DELETE CASCADE
) WITHOUT ROWID;
