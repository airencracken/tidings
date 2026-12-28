-- Schema 32: web pages members save by address.
--
-- A saved page is an entry of one internal source that nobody can follow,
-- see or refresh, private to its import_owner like a restored story. The
-- columns site and dropped are added in store.go. site is the page's host
-- name, shown as its source, and marks the entry as a saved page. dropped is
-- when its owner took it off their Saved shelf; Tidings deletes it a day later.
CREATE UNIQUE INDEX IF NOT EXISTS entries_saved_pages ON entries(import_owner,url) WHERE site<>'';
CREATE INDEX IF NOT EXISTS entries_dropped_pages ON entries(dropped) WHERE dropped>0;
