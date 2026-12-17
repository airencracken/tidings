-- Schema 28: how each source's recent feed checks went, for the Fetching
-- page and each source's page.
--
-- One row per check: when it ran, what came back, how many items the feed
-- listed, how many were new, how many Tidings could not use, whether every
-- item was new (stories between checks may have been missed), the size of
-- the response and how long it took. Nothing records who asked for a check
-- or who follows the source. Each source keeps only its last 50 checks.
CREATE TABLE IF NOT EXISTS feed_checks (
 id INTEGER PRIMARY KEY,
 feed_id INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
 at INTEGER NOT NULL CHECK(at > 0),
 outcome TEXT NOT NULL CHECK(outcome IN ('new','unchanged','not-modified','failed')),
 status INTEGER NOT NULL DEFAULT 0 CHECK(status BETWEEN 0 AND 999),
 items INTEGER NOT NULL DEFAULT 0 CHECK(items >= 0),
 added INTEGER NOT NULL DEFAULT 0 CHECK(added >= 0 AND added <= items),
 skipped INTEGER NOT NULL DEFAULT 0 CHECK(skipped >= 0),
 gap INTEGER NOT NULL DEFAULT 0 CHECK(gap IN (0,1)),
 bytes INTEGER NOT NULL DEFAULT 0 CHECK(bytes >= 0),
 millis INTEGER NOT NULL DEFAULT 0 CHECK(millis >= 0),
 error TEXT NOT NULL DEFAULT '' CHECK(length(error) <= 300)
);
CREATE INDEX IF NOT EXISTS feed_checks_recent ON feed_checks(feed_id,id);
