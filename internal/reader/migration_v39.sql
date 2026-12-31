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
