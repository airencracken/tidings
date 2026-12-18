-- Schema 29: directory profiles each server keeps up to date itself.
--
-- Discover matches directory sources by what their stories are about. The
-- profiles that ship with a release are only a starting point: this server
-- checks each directory feed about once a week, keeps its newest stories so
-- a feed that lists only ten items still builds a full profile over time,
-- and stores the resulting profile. Nothing here records who reads or
-- follows anything; the owner's catalog_refresh switch in instance_options
-- turns the checks off.
CREATE TABLE IF NOT EXISTS catalog_profiles (
 url TEXT PRIMARY KEY CHECK(length(url) BETWEEN 1 AND 2048),
 checked INTEGER NOT NULL DEFAULT 0 CHECK(checked >= 0),
 etag TEXT NOT NULL DEFAULT '' CHECK(length(etag) <= 1024),
 modified TEXT NOT NULL DEFAULT '' CHECK(length(modified) <= 128),
 failures INTEGER NOT NULL DEFAULT 0 CHECK(failures >= 0),
 profile TEXT NOT NULL DEFAULT '' CHECK(profile = '' OR json_valid(profile))
);
CREATE TABLE IF NOT EXISTS catalog_profile_stories (
 url TEXT NOT NULL REFERENCES catalog_profiles(url) ON DELETE CASCADE,
 key TEXT NOT NULL CHECK(length(key) BETWEEN 1 AND 512),
 title TEXT NOT NULL CHECK(length(title) <= 500),
 body TEXT NOT NULL CHECK(length(body) <= 2000),
 published INTEGER NOT NULL,
 PRIMARY KEY(url, key)
);
CREATE INDEX IF NOT EXISTS catalog_profile_stories_recent ON catalog_profile_stories(url, published DESC);
