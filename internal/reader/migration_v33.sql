-- Schema 33: the front pages of Hacker News and Lobsters.
--
-- Once a day this server reads which stories reached each front page. It
-- keeps them for a year, to find sites that keep coming back and to offer
-- each member a few stories a day. Nothing sent to either site says who
-- reads here or what. The owner's frontpages switch in instance_options
-- turns the checks off.
--
-- frontpage_sources is when each front page was last asked, and
-- frontpage_days the days whose stories are complete.
CREATE TABLE IF NOT EXISTS frontpage_sources (
 source TEXT PRIMARY KEY CHECK(source IN ('hn','lobsters')),
 checked INTEGER NOT NULL DEFAULT 0 CHECK(checked >= 0),
 failures INTEGER NOT NULL DEFAULT 0 CHECK(failures >= 0),
 etag TEXT NOT NULL DEFAULT '' CHECK(length(etag) <= 1024),
 modified TEXT NOT NULL DEFAULT '' CHECK(length(modified) <= 128)
);
CREATE TABLE IF NOT EXISTS frontpage_days (
 source TEXT NOT NULL CHECK(source IN ('hn','lobsters')),
 day TEXT NOT NULL CHECK(day GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
 PRIMARY KEY(source, day)
);
-- key is the story's id on that front page, and site its host name without
-- "www." A Lobsters story counts toward the day this server first saw it.
CREATE TABLE IF NOT EXISTS frontpage_stories (
 source TEXT NOT NULL CHECK(source IN ('hn','lobsters')),
 key TEXT NOT NULL CHECK(length(key) BETWEEN 1 AND 20 AND key NOT GLOB '*[^0-9a-z]*'),
 day TEXT NOT NULL CHECK(day GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
 title TEXT NOT NULL CHECK(length(title) BETWEEN 1 AND 300),
 url TEXT NOT NULL CHECK(length(url) BETWEEN 1 AND 2048),
 site TEXT NOT NULL CHECK(length(site) BETWEEN 1 AND 253),
 points INTEGER NOT NULL DEFAULT 0 CHECK(points >= 0),
 PRIMARY KEY(source, key)
);
CREATE INDEX IF NOT EXISTS frontpage_stories_day ON frontpage_stories(day);
CREATE INDEX IF NOT EXISTS frontpage_stories_site ON frontpage_stories(site, day);
-- frontpage_sites is what this server learned about a site that keeps
-- coming back: the feed it offers, if any, and what its stories are about.
CREATE TABLE IF NOT EXISTS frontpage_sites (
 site TEXT PRIMARY KEY CHECK(length(site) BETWEEN 1 AND 253),
 checked INTEGER NOT NULL CHECK(checked >= 0),
 feed TEXT NOT NULL DEFAULT '' CHECK(length(feed) <= 2048),
 title TEXT NOT NULL DEFAULT '' CHECK(length(title) <= 300),
 profile TEXT NOT NULL DEFAULT '' CHECK(profile = '' OR json_valid(profile))
);
-- A member's stories for one day are chosen once, so the page does not
-- change while they read it, and are deleted about a week later. hidden sites are ones they turned down.
CREATE TABLE IF NOT EXISTS frontpage_picks (
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 day TEXT NOT NULL CHECK(day GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
 picks TEXT NOT NULL CHECK(json_valid(picks)),
 PRIMARY KEY(user_id, day)
);
CREATE TABLE IF NOT EXISTS frontpage_hidden (
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 site TEXT NOT NULL CHECK(length(site) BETWEEN 1 AND 253),
 PRIMARY KEY(user_id, site)
);
