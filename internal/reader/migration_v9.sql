CREATE TABLE IF NOT EXISTS saved_interests (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    phrase TEXT NOT NULL CHECK(length(phrase) BETWEEN 1 AND 200),
    PRIMARY KEY (user_id,phrase)
);
