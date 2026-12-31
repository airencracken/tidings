-- Schema 39: checks of the small sites Wander shows.
--
-- feed is the site's feed address. failures counts checks in a row that got
-- no answer, and doubts the ones in a row where the site did not seem to be
-- itself, with why. stories are its newest pages, and sense is where the
-- topics net places it, to notice when it becomes about something else.
-- Nothing here is about a member.
CREATE TABLE IF NOT EXISTS small_web_checks (
 feed TEXT PRIMARY KEY CHECK(length(feed) BETWEEN 1 AND 2048),
 checked INTEGER NOT NULL DEFAULT 0 CHECK(checked>=0),
 failures INTEGER NOT NULL DEFAULT 0 CHECK(failures>=0),
 doubts INTEGER NOT NULL DEFAULT 0 CHECK(doubts>=0),
 why TEXT NOT NULL DEFAULT '' CHECK(why IN ('','moved','language','spam','subject')),
 etag TEXT NOT NULL DEFAULT '' CHECK(length(etag)<=1024),
 modified TEXT NOT NULL DEFAULT '' CHECK(length(modified)<=128),
 stories TEXT NOT NULL DEFAULT '[]' CHECK(length(stories)<=20480 AND json_valid(stories) AND json_type(stories)='array'),
 sense TEXT NOT NULL DEFAULT '' CHECK(length(sense)<=512),
 CHECK((doubts=0)=(why=''))
) WITHOUT ROWID;
-- Sites that followed sources link to. seen is when the newest story with
-- such a link came out. Only the site is kept, not the address, which may
-- hold someone's sign-in code. Who sees a site goes by the sources they
-- follow themselves, so nobody learns what another member follows.
CREATE TABLE IF NOT EXISTS site_links (
 feed_id INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
 site TEXT NOT NULL CHECK(length(site) BETWEEN 1 AND 253),
 seen INTEGER NOT NULL CHECK(seen>=0),
 PRIMARY KEY(feed_id,site)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS site_links_site ON site_links(site);
-- What a look at each of those found. small says it is by one or a few people
-- and fit to show; its pages are in small_web_checks. again is when to look
-- once more at one that was not.
CREATE TABLE IF NOT EXISTS found_sites (
 site TEXT PRIMARY KEY CHECK(length(site) BETWEEN 1 AND 253),
 again INTEGER NOT NULL CHECK(again>=0),
 small INTEGER NOT NULL DEFAULT 0 CHECK(small IN (0,1)),
 title TEXT NOT NULL DEFAULT '' CHECK(length(title)<=200),
 feed TEXT NOT NULL DEFAULT '' CHECK(length(feed)<=2048),
 sense TEXT NOT NULL DEFAULT '' CHECK(length(sense)<=512),
 CHECK(small=0 OR feed<>'' AND title<>'')
) WITHOUT ROWID;
CREATE UNIQUE INDEX IF NOT EXISTS found_sites_feed ON found_sites(feed) WHERE small=1;
