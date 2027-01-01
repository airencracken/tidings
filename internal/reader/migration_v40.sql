-- Schema 40: web search set up in Admin.
--
-- value is SearXNG's address, or the key for Brave Search or Kagi. A key is
-- never shown again after it is saved. What the server's configuration sets
-- comes first, and is not copied here.
CREATE TABLE IF NOT EXISTS search_services (
 id TEXT PRIMARY KEY CHECK(id IN('searxng','brave','kagi')),
 value TEXT NOT NULL CHECK(length(value) BETWEEN 1 AND 2048),
 engines TEXT NOT NULL DEFAULT '' CHECK(length(engines)<=800),
 CHECK(engines='' OR id='searxng')
) WITHOUT ROWID;
