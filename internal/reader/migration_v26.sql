-- Schema 26: a member's own reading history, for the Your reading page.
--
-- One row per member, story and action, holding when the member last took
-- it: read, saved, skipped or opened. Rows are written only for actions the
-- member takes on that story, never for versions marked along with a group,
-- for restores or for imports, and they are removed when the member undoes
-- the action. Only the member's own page reads them. Rows older than a year
-- are pruned, and the owner's reading_dashboard switch in instance_options
-- (added by readingDashboardColumns in store.go) stops recording and
-- deletes them all.
CREATE TABLE IF NOT EXISTS reading_events (
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 entry_id INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
 kind TEXT NOT NULL CHECK(kind IN ('read','saved','skipped','opened')),
 at INTEGER NOT NULL CHECK(at > 0),
 PRIMARY KEY(user_id,entry_id,kind)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS reading_events_recent ON reading_events(user_id,at);
