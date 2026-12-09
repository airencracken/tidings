CREATE TABLE IF NOT EXISTS reader_layouts (
 user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 page_width TEXT NOT NULL CHECK(page_width IN ('standard', 'wide', 'full'))
);
