# Tidings releases

Each release lists what members and owners will notice, then notes for the
person who runs the server. Versions after 0.35.0 back up an older
database before changing it. Going to 0.35.0 or earlier, back up the stopped data
directory yourself. Either way, keep a recent copy on another machine.

## 0.38.0

Share links can bring people in, you can send someone a page you found in
Wander, and owners can set up web search without editing a file.

**A share link can let people join.** Every link still starts out only showing
the story. When you make one, you can choose more:

- **They can ask, and an owner decides.** The page ends with "Want to read here
  too? Ask to join". The owners see whose link it was and which story.
- **They can join straight away, without approval.** Owners can choose this
  once one turns it on. You pick how many people, from 1 to 25, and the first to
  use the link get the places. Revoking the link ends any that are left.

**Send to someone** in Wander passes a page to others in your household. If the
site allows it, they can read it in Tidings.

**From small sites** is new on a name's page, such as a person or a company. It
shows up to three pages from small sites with that name in their title, and you
can follow the trail from each. It goes by the word alone, so "Amazon" can lead
to the river.

**Requests to join are easier to answer.** "Decline" is readable in every color
theme, and a waiting request no longer makes pages scroll sideways on a phone.

### If you run the server

- **Let share links admit people without approval**, under **Admin**, **Sharing
  by link**, is new and off. Turning it off again also stops links already out
  there letting people in. Letting people ask follows your setting for requests
  to join.
- **Web search** can be set up under **Admin**, with SearXNG, Brave Search or
  Kagi. Tidings tries a search before it saves. Your environment settings keep
  working and come first. A key saved there is kept in the database, so backups
  hold it too.
- The database needs an upgrade, which happens when the new version starts.
  Tidings makes a verified backup first. An older version can't open the
  upgraded database.
- This release uses Comfylib 0.24.0.

## 0.37.0

**Wander** shows you small, personal sites, one page at a time, and muting a
topic catches far more of the stories about it.

**Wander**, on **Discover**, comes with several hundred small sites. **Another**
goes to the next. Sites your sources recommend or link to, or that match your
interests, take turns, and every third one is a surprise. Nothing about where
you went is stored.

- **Follow the trail** shows who recommends or links to a site, and where it
  leads in turn. Each site opens below the last, so you can go back up and take
  another way.
- **Hide this site** works at once, for you alone. You can bring it back at the
  bottom of the page.
- If the owner turns it on, Wander also adds small sites that your own sources
  link to. You only see the ones your sources lead to, so nobody learns what
  someone else follows.

**Muted topics and interests know abbreviations.** When at least two of your
sources spell one out, as in "electric vehicle (EV)", an interest or muted topic
matches both forms. Short plurals such as "EVs" match too.

**Also hide stories that seem to be about this** is a new choice next to each
muted topic, off until you choose it. Tidings learns which words go with the
topic from your own stories, and hides others that use several of them. It gets
some wrong, more so for a broad topic. A page lists what it hid and why, and
**Bring back** returns a story for good.

**Following a source keeps you where you were.** Discover, Wander, Link radar
and the sites that keep coming up no longer send you to your Sources page.

### If you run the server

- **Small sites in Wander**, under **Admin**, is new and off. While it is on,
  your server looks at each site about once a week, for newer pages, and leaves
  out ones that have closed, moved or been taken over. It also looks at the
  sites your members' sources link to, about one a minute. It asks for home
  pages and feeds, never for the links in a story. They can see your server's
  address.
- The database needs an upgrade, which happens when the new version starts.
  Tidings makes a verified backup first. Leave room on the disk for up to two
  more copies of the database.
- This release uses Comfylib 0.23.0.

## 0.36.0

**Worth a look** is a new page of up to 12 stories, and every upgrade that
changes the database now makes a backup first.

**Worth a look** replaces **Interest matches**. It mixes stories about your
interests from sources you follow with up to six from places you don't, such as
articles that several of your sources link to. Each one says why it is there,
and you can follow its source from the list. Old links and bookmarks lead to the
new page. The filters that Interest matches had are gone.

- A third small neural network finds stories about an interest that don't use
  its words. It reads English, and it is sometimes wrong. If a word has two
  meanings, open **Which meaning?** and add one, such as "buildings" for
  "architecture". That narrows the list, but a story that uses the word the
  other way can still get through.
- Every interest gets a turn, so one busy subject doesn't fill the page.
- Sources you open or save stories from come higher, and ones you skip come
  lower. Only your own reading counts, and nobody else's list changes.
- **Less like this** hides a story and up to ten that are very close to it, on
  this page only. It doesn't count against the source. You can look over your
  choices and undo them.

The list is made on your server, from stories it already has.

**In the news** is the new name of Who's in the news, now at `/news`. The old
address still works.

**A backup before every database upgrade.** When a new version has to change the
database, as this one does, Tidings first makes a verified backup of it. If it
can't, it changes nothing and tells you why. The backup is on the same disk, so
keep a copy on another machine too.

### If you run the server

- The program is about 8 MiB larger, because the network is part of it.
- The database needs an upgrade, which happens when the new version starts.
  Leave room on the disk for up to two more copies of the database. See
  [automatic backups](automatic-backups.md) if there isn't enough.
- The SSH reader still lists Interest matches, which go by words alone.
- This release uses Comfylib 0.23.0.

## 0.35.0

Discover suggests sources from what you actually read, and the sites your
sources cite are ones you might want to follow.

**Better suggestions in Discover.** The small network that finds topics now also
helps choose sources. It compares each one in the directory with the stories you
opened, read or saved in the last month, with what you read from each of your
sources, and with the sources you follow. The words those stories share still
count, as before. If you only open the space stories on a general news site,
you are shown space sources. Each suggestion says why, such as "Close to Krebs
on Security", and the subjects are mixed so one does not fill the page.

Household sources count if you joined them. A source you mostly skip no longer
guides suggestions, and one you already follow at another address is left out.
It all runs on your server, for you only.

**Link radar** no longer suggests following YouTube, GitHub, Wikipedia and other
places everyone links to, or large news outlets. Writers on Substack, Medium
and similar hosts are listed one by one. A video or project that your sources
mention still appears among the links.

The database is unchanged. This release uses Comfylib 0.22.2.

## 0.34.0

You can now follow a name, more reports of the same news are stacked together,
and you can fix a stack that is wrong.

**Follow a person, organization, place or thing.** Choose **Follow a name** on
a story, **Follow** in **Who's in the news**, or type a name under
**Following**. Its page shows the last 30 days of stories about it from your
sources, then those that only mention it. Your name corrections apply. You can
follow up to 50 names, and only you see them.

**Better stacks.** Two publishers often write very different headlines about
the same news. Tidings now also stacks them when both headlines share a name
and enough other words. Like the names and topics, this works best in English.

**Not the same story?** is a new choice on every stack. Say which story does
not belong, then choose **Different story** if they are related, or
**Unrelated** if they have nothing to do with each other. It becomes unread and
stands alone from then on, for you only. **Review names and topics** lists the
stories you separated, where you can put them back or download them.

A story's own page now lists the rest of its stack under **Other coverage**,
with the same choice, even after you have read them.

This release upgrades the database to schema 36, which adds tables for followed
names and separated stories, and groups recent stories again. Stop Tidings and
back up the data directory first; older versions cannot open it afterward. This
release uses Comfylib 0.22.1.

## 0.33.0

Tidings now works out what your stories are about, and who is in them. Two
small neural networks come inside the program and run on your own server. They
use no AI service and send nothing anywhere.

**Topics for stories that have none.** Many publishers do not say what a story
is about. Tidings now chooses from 49 topics for those, and marks them as its
guess. Your interests, search and reading dashboard use them. A muted topic
hides a story only when Tidings is very sure. When it cannot tell, it says
nothing.

**Who's in the news** is a new page, listed with your reading shelves. It shows the people,
organizations, things and places that two or more of your sources wrote about,
with the ones that come up more than usual first. Each has a headline that says
why, and small bars for the last two weeks. Every story also shows **Who's in
it**.

Both make mistakes. Correct a name or a topic where you see it and it changes
at once, for you only. **Review names and topics** lists your corrections, and
you can download them to train the networks again. They were trained on public
text, never on what members read. Both expect stories in English.

**Front pages** now adds stories through the day instead of choosing them after
it ends. Tidings looks every hour, new stories go on top, and the ones already
there stay where they are. A day settles at noon UTC the day after.

Sources are checked more often: every ten minutes to every hour for active
ones, and at least every six hours for quiet ones. A publisher that asks for
longer waits still gets them.

For the person who runs the server: the program grows by about 6 MB. After the
upgrade, Tidings reads your stored stories for topics in the background, about
5,000 a minute, newest first. With **Front pages** on, it now asks
`hn.algolia.com`, `lobste.rs` and `tildes.net` about once an hour.

This release upgrades the database to schema 35, which adds tables for topics
and corrections. Stop Tidings and back up the data directory first; older
versions cannot open it afterward. This release uses Comfylib 0.22.1.

## 0.32.0

**Front pages** is a new shelf with a few stories a day from Hacker News,
Lobsters, Tildes, Bear Blog, Pinboard, Arts & Letters Daily and Longreads. It
is off until the owner turns it on under **Admin**, **Front pages**. A day has up to five stories close to your reading and the two most upvoted. It
is chosen once, after the day is over, so nothing reshuffles. Stories you
already get from your sources are left out.

With it on, **Discover** also suggests sites that keep reaching those front
pages, month after month, and have a feed you can follow. **Not for me** hides
one.

No account is needed, and your reading is not sent anywhere. The first stories
appear within minutes of turning it on and the first sites over the next few
hours. See [Front pages](../README.md#front-pages) for how it works.

The source directory adds Hacker News and Terminal Trove, both under Tech.

Discover no longer ranks Hacker News and Lobsters by the word "comments", which
every story in their feeds links to.

For the person who runs the server: with **Front pages** on, your server
contacts `hn.algolia.com`, `lobste.rs`, `tildes.net`,
`bearblog.dev`, `feeds.pinboard.in`, `www.aldaily.com`, `longreads.com` and the
sites that keep coming up. Until then it contacts none of them.

This release upgrades the database to schema 33, which adds the front page
tables and grows it by about 3 MiB. Stop Tidings and back up the data directory
first; older versions cannot open it afterward. This release uses Comfylib
0.22.1.

## 0.31.0

Owners now see a warning when automatic backups have stopped. It appears on
the reading page and says when the last good backup was made.
The admin page explains why and gives the setting to change. Members never see it. One
failure that passes on the next try does not cause a warning.
See [automatic backups](automatic-backups.md).

A backup that is over a size limit or fills the disk now waits for the next
scheduled backup, a day later by default, instead of trying again every 15
minutes. Set `TIDINGS_BACKUP_INTERVAL` to `0` to turn off automatic backups and
the warning.

The database is unchanged. This release uses Comfylib 0.22.0.

## 0.30.0

Connect Tidings to Overlook without copying a token. Press **Connect** in
Overlook, check what it will be able to read, and allow it with your Tidings
password. You have one reading token, so connecting replaces any token you
already use; the approval page says so first. If you need to sign in on the
way, Tidings brings you back to the approval page. You can still create a
token by hand.

Overlook's Today page can now show stories your household sent you, with who
sent each one and their note. A story leaves Today when you open it or dismiss
it. Looking at Today marks nothing.

Overlook can also search your stories along with your other apps. It finds what
your story search finds, and Tidings keeps no record of what you search for.

Overlook's Sunday paper can show the stories you and your household sent each
other during the week, with the notes. It never says who opened or read them.

An existing reading token was not approved for senders, notes or searching, so
it keeps reading only your shelves. To allow all of it, connect again from Overlook
or create a new token.

Save any web page. **Save a web page**, next to your Saved shelf, takes an
address and keeps the page's readable text with your saved stories, where you
can highlight, search, send, share and export it. It shows when you saved it
and, if the page says, when it was published. If the site will not let
Tidings read the page, the link is saved and Tidings says why. Other members
cannot see that you saved it. A page you remove from Saved is deleted a day later, unless
a highlight, a followed story, a working share link or someone you sent it to
still needs it. On Android, install Tidings from Chrome and it appears in the Share
menu of other apps. This needs HTTPS. See
[Saving any web page](../README.md#saving-any-web-page), which also covers
iPhones.

For the person who runs the server: this release upgrades the database to
schema 32. Schema 31 records what each reading token was approved for; schema
32 adds three columns and two indexes for saved web pages. Back up the
data directory first; older versions cannot open it afterward. They also refuse
a personal export that contains saved web pages. The Content Security Policy
now allows the app manifest at `/static/manifest.json`; if a proxy sets its own
policy, add `manifest-src 'self'`. Connecting needs HTTPS, or both apps
on the same machine. `TIDINGS_HOME_HTTP=true` also allows plain HTTP at private
IP addresses, unencrypted, and can list names and other ranges; it is off by default. See
[plain HTTP on a home network](deployment.md#plain-http-on-a-home-network). If a proxy limits which paths reach Tidings, let
`/connect` and `/connect/` through.

Sharing a story by link shows the whole article when the feed already sent
it, with its headings, tables and cached pictures. Before, only stories
fetched with **Get full story** did, and a long article arrived as cut-off
plain text. This applies to links you have already made.

The setting to fetch full stories automatically now works however you open a
story: from its headline, the keyboard, **Next story** or Overlook. Before,
only **Read here** did it, and the shelf waited up to ten seconds first. The
story now opens at once with the feed's copy and the full text takes its place
when it arrives. If you have already started reading, it waits behind **Show
the full story**. Leaving early still saves the copy. The setting stays off
unless you turned it on, under **Reading preferences**.

This also fixes a fault from 0.27.0. After two failed full stories, even PDFs
or pages without text, Tidings silently stopped fetching everything in that
feed for a day. It now goes by website instead of feed and counts only real
refusals. The pause starts at ten minutes, grows to six hours at most while the
site keeps refusing, follows the site's own `Retry-After`, and ends with the
first success. The story page says when a site is being given a rest, and
**Get full story** always tries.

**Add a source** takes a site's address. Tidings follows its feed, asks which
one when there are several, and says so when a page has none. It used to add
the page itself, which then failed.

Search finds words in a full story you fetched but never marked. When the
connection drops at the end of a story, Tidings says so and marks it read once
you are back online. The **m** key marks a read story unread. The header
picture is 22 KiB instead of 1.3 MiB, so a first visit loads far less.

Reading tokens now work when the HTTPS proxy is on another machine or in front
of a container. List the proxy's address in `TIDINGS_TRUSTED_PROXIES`, which
the example `docker-compose.yml` now passes on, and have it set
`X-Forwarded-Proto`. Before, Tidings refused every reading token there.

This release uses Comfylib 0.21.0.

## 0.29.0

Discover reaches past the directory. **See who a site reads** looks on a
site you name, or on one of the sources you read most, for the list of sites
its writer reads, and shows the ones you don't follow yet. Many blogs publish
such a list as a blogroll or a "Sites I read" page. No search provider is
involved, and Tidings asks a site only when you press the button.

You can judge a source before following it. **See today's headlines** on any
card fetches that feed and shows its newest stories and how often it posts.
**Try for two weeks** follows sources as a trial that undoes itself: keep the
ones you like from **Sources**, and the rest are unfollowed when the time is
up. The reading view reminds you three days before a trial ends, so nothing
disappears by surprise. Stories you saved stay, and an ended trial is listed
for two weeks in case you change your mind.

For the person who runs the server: this version moves the database to
schema 30, which adds a table of trial follows. Older versions cannot open
it afterward, so back up the stopped data directory before upgrading.

Pages shared by link now read like the story page, with a large picture, and
chat apps preview them with the title, source, summary and picture. Your note
and name stay out of the preview. On a phone, **Send…** opens your apps to
share the link. Tidings says when a link would show only the feed's summary.

Stories no longer show a publisher's share buttons and social badges, which
could stack up at full size in the middle of an article. Small icons keep the
size the publisher gave them. On the story page, **Follow updates** and **Fetch
full story again** moved under **More**.

On a phone, the header is one row with the name, **Jump to** and **Account**
over a second row of links you swipe. It used to take up to a third of the
screen. The shelves
fold behind one line that names the open shelf, so stories start much higher.
Wide screens look the same.

This release uses Comfylib 0.20.0.

## 0.28.0

Discover is now one page for finding new sources, ranked by what you
actually read. Tidings learns from the stories you open, read, save and
skip over the last 30 days, and from what you already follow, and puts the
directory sources closest to that first, each with the reason in plain
words ("Close to your reading: ..."). Every directory card shows what the
source writes about, how often it posts and a few recent headlines, so you
can judge it before following. Discover also lists sites your sources
cite that Tidings can check for a feed. These rankings use only your own
reading and are never shown to anyone else.

The source profiles behind Discover are kept current by your own server.
In the background it checks about one directory feed a minute, so each
source is looked at about once a week, keeps its recent stories and
rebuilds its profile, so thin feeds fill out over a few weeks. Sources
someone on the server already follows use the stories Tidings has already
fetched. The owner can turn this off under **Admin**, **Directory
profiles**; Discover then uses the profiles that shipped with the release.

Feeds are checked more often. Tidings used to double a source's wait after
every check that found nothing new, so quiet nights pushed even busy
sources toward a day between checks. A source that published in the last
two weeks is now checked by how often it posts, from every 15 minutes to
every two hours. **Refresh feeds** is never dropped or held behind
scheduled checks, "Next check" times are always real, a source the
publisher called gone says it will not be checked again, and fetching
status shows only when your own sources are waiting.

Full stories arrive whole more often. A story the publisher splits into
parts around ads, as Ars Technica does, used to stop after the first part
with nothing to say so; it is now joined, with the pictures between its
parts. Very long stories keep their ending. **This is only the opening**
now needs evidence: metered sites such as The Verge that send the whole
story no longer get the note, or an **Opening only** label after two
fetches. A page too complex to read no longer marks its source as refusing
fetches. **This is the feed's summary** appears only when the feed's copy
ends like a summary. Sponsor boxes, newsletter and subscribe pitches in
six languages, ad labels, author boxes and writers' plugs are left out,
without taking real links with them.

Stories show more of what the publisher sent. An embedded video, audio
player or other embed becomes a link such as "Video on youtube.com". With
feed images off, each picture leaves a link with its description instead
of vanishing, and a comic's hover text appears as a caption. Lazy-loaded
pictures now appear, the story picture no longer repeats the first picture
in the story, and WordPress emoji stay text-sized. Numbered lists, table
headers, quote attributions and footnotes come through, wide tables scroll
on phones, and words no longer run together in summaries. Highlights are
marked with an underline as well as their tint. Share pages link the
pictures they do not show.

Feeds are read more carefully. Podcast episodes keep their own titles
instead of a shorter iTunes title, titles keep text in angle brackets
such as "<dialog>", YouTube videos carry their descriptions, and stories
from feeds without identifiers no longer come in twice when a tracking
field in their link changes. Times given without a time zone are matched
to the publisher's clock, more date formats are understood, feeds in
older encodings or with a byte order mark open, and JSON Feed is
supported. More pictures are found, including podcast episode art and
full-size Blogger images, and "The post ... appeared first on" lines are
gone.

Story stacks keep lookalikes apart: "Fed won't cut rates" and "Fed will
cut rates", daily puzzle answers for different days, "Arsenal beat
Chelsea" and "Chelsea beat Arsenal", and one source's daily briefings.

For the person who runs the server: this release upgrades the database to
schema 29, which adds the directory profile tables and the owner's switch,
and turns on background directory checks, about one request a minute to
directory publishers. Back up the stopped data directory before
upgrading; an older binary cannot open the upgraded database. Backups that
hold a story longer than 64,000 characters can be restored only by this
version or newer.

## 0.27.0

Tidings now tells you when you have not got the whole story. Many
publishers send readers who are not signed in only a story's opening and a
subscription pitch, which Tidings used to show as if it were the whole
story, pitch and all. When the publisher's page says the story is longer, or
marks it for subscribers, the end of the text now says **This is only the
opening**, how many of the story's words arrived, and links to the rest. A
story shown from the feed's short summary says **This is the feed's
summary**, with **Get full story** and a link to the original. A story with
neither note is the whole story. Subscription pitches are left out of
fetched text.

A source whose recent full stories all arrived cut short, or were refused,
labels its stories **Opening only** or **Summary only** on the shelves, and
its source page explains why. One whole story clears the label. For a source
that refuses fetches, **Read here** opens the feed's summary at once instead
of waiting for the refusal, and tries again once a day, so a publisher that
only refused for a while gets its label cleared by the next whole story. Tidings keeps only the last five outcomes for
each source, with no record of who fetched.

A new **Fetching** page, under **Sources**, shows whether Tidings is getting
everything from your sources. Each source gets a health name in words, a
bar for each of the last 14 days of stories, and its check counts and timing;
problem sources come first, and **Needs attention** hides the rest. A source
whose feed was entirely new at a check may have lost stories between checks,
so it is labeled **May miss stories** and Tidings checks it again sooner.
Items with no link Tidings can open, which used to disappear without a word,
are now counted. Each source's page lists its last 20 checks. Tidings keeps
each source's last 50 checks and nothing about who asked for one or who
follows the source; the owner sees other members' private sources only as a
count.

Story grouping reads amounts the way publishers write them: "$2B",
"$2bn", "$2 billion" and even "$2 bilion" are one amount, so coverage of
the same fine or deal is stacked together. Before, a headline giving
"$2B" and one giving "$2 billion" were kept apart because their numbers
seemed to differ. Upgrading regroups your newest 4,000 stories with the
new matching.

For the person who runs the server: this release upgrades the database to
schema 28, which adds three columns and a table of recent feed checks, and
regroups recent stories. Back up the stopped data directory before
upgrading; an older binary cannot open the upgraded database.

## 0.26.1

Fixes two of 0.26.0's new tests, which occasionally failed on random
inputs where rounding moved a chart's edge by a hundredth of a percent.
Tidings itself is unchanged; this matters only if you build it with its
tests, such as Gentoo's `test` USE flag.

## 0.26.0

**Your reading** draws your history as charts instead of lists. A bar
splits what you read, saved and skipped; a calendar shades each day by how
many stories you read; and each topic, source and tag gets a two-sided bar,
skipped to the left of the center line and read to the right. Point at or
tab to any mark for its numbers. Every chart has **Show as a table** for the
same figures, and the colors are chosen to stay distinct for colorblind
readers in both themes.

Tidings now uses American spelling throughout: **Site colors**, color
palettes and the rest.

Nothing changes for the person who runs the server: there is no schema
change, and an older 0.25.0 binary still opens the data directory.

## 0.25.0

The story page follows the page width you choose under **Layout**. Wide and
Full width used to widen only the shelves; Standard keeps the narrow
reading column.

A story covered by several sources appears as a stacked card that says how
many sources covered it and lists their headlines, instead of a small
**Other versions** link. Upgrading regroups your newest 4,000 stories, so
coverage you already had groups too; 0.24.0 grouped only stories fetched
after the upgrade.

Reaching the end of a story after a few seconds on the page marks it read,
with **Mark unread** at the foot of the story to undo it. Time in a
background tab does not count. Each reader can turn this off under
**Reading preferences**. **Mark this page read** is gone from the shelves,
because one click could hide a page of stories nobody looked at; the
morning edition and story groups keep their own buttons.

For the person who runs the server: Tidings upgrades its database to schema
27, which adds the reading preference and regroups recent stories once.
Back up the stopped data directory before upgrading.

## 0.24.0

Share links show pictures. When the owner has turned on **Feed images**, a
share page shows the story's picture and, on a full story, the article's
pictures, served by Tidings from its own cache. Only pictures Tidings already
cached when a member read the story appear; a visit never makes Tidings
contact a publisher, and the page still loads nothing from other sites.

Story grouping finds far more coverage of the same story. It now weighs the
words of headlines and feed summaries by how rare they are on your shelf, so
reports worded differently by each publisher, or a publisher's live page and
its report, appear as one story with **Other versions**. Tested against
twenty news feeds, it grouped eleven stories across publishers where it used
to group one. Stories already grouped stay grouped; new groups form as feeds
refresh.

Muted topics catch far more. A muted topic now also matches the section
names in a story's link and matches singular or plural, so muting “sports”
hides stories filed under a sport section or labeled “Sport”. On a sample of
real feeds, muting “sports” hid 94 of 97 sport stories, up from 6.

**Your reading** shows what you read, save and skip most, by publisher
topic, source and tag, over the last 7, 30 or 90 days or dates you choose.
Save a topic as an interest or mute it from the same page. Only you can see
it; owners can turn reading history off under Admin, which deletes it.

For the person who runs the server: this release upgrades the database to
schema 26, adding the `reading_events` table and the `reading_dashboard`
setting (on). Existing read and skip markers are not turned into history, so
pages start empty. Stop Tidings and back up the data directory before
upgrading; older versions refuse to open the upgraded database. Reading
history is stored in the database, so backups include it.

Pictures on a share page load from
`GET /share/{token}/image` and `GET /share/{token}/image/{key}`, which are
already under `/share/`. They are rate limited per client network separately
from page visits.

## 0.23.0

Discover new sources from topics, publishers, similar feeds and links your
sources cite. **Link radar** ranks references by publishing domain and your
interests. Compare up to six sites before following them. Explore six starter
collections and 32 new English-language feeds.

Tidings learns phrases and shows why stories match your interests. Save a learned
topic to keep it. Refreshes leave room for other publishers while a slow site
responds. Terminal readers can get snapshots. Review invitations and working
story links, including plain-text previews.

Press Ctrl K or Command K to open **Jump to**. With connected apps, type
`@` to browse shortcuts or enter a search and choose its destination.
Typing stays local. Only the app you choose receives the search.

This release uses Comfylib 0.19.0. Back up the data directory before upgrading.

## 0.22.0

Let people ask to join. Tidings is still invitation-only unless an owner turns on **Let people ask to join** in the members panel under **Admin**. Then anybody can ask at `/ask`, linked from the sign-in page: they choose a username and a password of 12 characters or more and write a message to the owners of up to 500 characters. That makes a pending account, which can do nothing: signing in with it shows only the waiting page, where the person can sign out or withdraw and delete the request. It gets no session, reading token, share links, sent stories, household table, morning edition or SSH reader, and is never offered under **Send to someone**. Owners see a count of waiting requests beside **Admin** and the queue in the members panel, and choose **Approve** or **Decline** for each. Approval makes an ordinary member, never an owner, and their entry in the members panel records who approved them, when, and their message. Declining deletes the account and frees the username, and requests nobody answers are deleted after 30 days. Owners can change how many requests may wait at once (default 50) and how many one visitor may send an hour (default 5). Invitations work as before and need no approval. `tidings set-password` works on a pending account and leaves it pending. Tidings sends no email about requests.

For the person who runs the server: this release upgrades the database to schema 25, adding request columns to `users` (`join_nonce`, `join_requested_at`, `join_message`, `join_via`, `join_approved_at`, `join_approved_by`), the `ask_to_join` switch (off) and the two limits to `instance_options`, an index, and triggers that refuse a pending account a session, reading token, share link, sent story or morning edition. Existing accounts stay members. Stop Tidings and back up the data directory before upgrading; older versions refuse to open the upgraded database. Waiting tickets are signed with a new key, `join-ticket.key`, which Tidings creates in the data directory on first start; backups do not include it, and a restored instance makes a new one, which only sends anybody waiting back to the sign-in page. If a proxy limits which paths reach Tidings, let `/ask` and `/ask/` through. The request form is rate limited per client network, so set `TIDINGS_TRUSTED_PROXIES` correctly behind a proxy.

This release uses Comfylib 0.18.0 and its OIDC module 0.1.1, and its binaries are built with Go 1.27.5.

## 0.21.0

Share a story by link with someone who has no account. Open a story, choose **Share by link**, pick how long it works (1 day, 1 week, 1 month, 3 months or 1 year), add a note and any of your highlights, and copy the link, which is shown once. The visitor sees the full story if you fetched it with **Get full story**, otherwise a preview with the feed's summary, plus your note, your chosen highlights, your username, the expiry and a link to the original article; never pictures, and nothing else about your household. Your links are listed on the story and under **Your share links**, where you can revoke them. A story can have 10 working links at a time and each member 100. Owners see every member's working links under **Admin**, can revoke any, and can turn sharing by link off, which stops every existing link until it is back on. Suspending a member, or resetting their password with `tidings set-password`, revokes their working links; changing your own password keeps them, and **Revoke all my links** stops all of yours at once after you tick a box to confirm, then says how many it revoked. Personal exports list your share links without the links themselves.

For the person who runs the server: this release upgrades the database to schema 24, adding the `share_links` table and the `outside_sharing` setting (on). Stop Tidings and back up the data directory before upgrading; older versions refuse to open the upgraded database. Sharing by link needs `TIDINGS_BASE_URL`. The public page is `GET /share/{token}`, outside the signed-in area; if a proxy limits which paths reach Tidings, let `/share/` through. Visits are rate limited per client network, so set `TIDINGS_TRUSTED_PROXIES` correctly behind a proxy.

This release uses Comfylib 0.17.0 and its OIDC module 0.1.1, and its binaries are built with Go 1.27.5.

## 0.20.1

Tidings 0.20.0 was tagged but never published, so 0.20.1 is the first release of this series and contains everything listed under 0.20.0. Its binaries are built with Go 1.27.5, which fixes the standard library vulnerabilities GO-2026-7037, GO-2026-7038, GO-2026-7039, GO-2026-7049, GO-2026-7051 and GO-2026-7052. If you build from source, use Go 1.26.12 or later on 1.26, or 1.27.5 or later on 1.27.

This release uses Comfylib 0.15.1.

## 0.20.0

Send a story to someone in your household with a short note. It waits on their From your people shelf, and they can read that story without following its source. Recipients can dismiss it, senders can withdraw it until it is opened, and anyone can turn off receiving stories under Your account. The SSH reader and the reading-shelf API (`shelf=shared`) include the new shelf, and personal exports list the stories you sent and received.

Highlight passages in saved stories and add private notes. Highlights stay anchored when an article is re-rendered, are listed rather than lost if its text changes, and appear in the Highlights view, in reading-pack EPUBs and in personal exports. Selecting text works with a mouse, touch or keyboard; typing the passage works without JavaScript. Highlight notes and notes on shared stories are cleaned by the same rules as other Comfyware apps: trailing spaces on each line and runs of more than one blank line are removed, and a lone carriage return becomes a line break.

Play podcast episodes from audio enclosures in the browser's own player, streamed directly from the publisher; Tidings never downloads or proxies media. Story pages show the episode length when the feed gives it, remember where you stopped and your playback speed, and a Listening shelf lists episodes in progress. Only public `http` and `https` audio addresses are accepted, and only story pages with an episode allow media in their Content Security Policy. An episode whose address host is anything other than a plain host name or IP address, with an optional port, gets no player, so a feed cannot add its own directives to that policy. The SSH reader shows the episode address and length.

Reading pages stay quick on a long history. On a test household of 10 members, 500 sources and 200,000 stories, the reading table, household table, groups, tags and the reading-shelf API went from 0.6 to 0.8 seconds to under 5 milliseconds; Saved, Skipped and Unclear stories no longer read every story; and a fully read Unread shelf went from about 0.5 seconds to about 0.1. Run `make scale` to repeat the measurement. Fetches that bring no new stories now take a few milliseconds instead of most of a fifth of a second on such a household, so pages no longer wait behind them.

Stories keep their real publication dates when a feed writes them as `Mon, 2 Jan 2006 15:04:05 GMT`, leaves out the weekday or seconds, names a US time zone, or uses ISO 8601 without a colon in the offset. These used to arrive as brand new. RSS items whose only address is a permalink `guid` are no longer dropped.

Fetching is politer. Checks are spread out so sources added together drift apart, a failing source waits longer between tries (up to six hours) and its error says how long, a publisher's `Retry-After` holds even for **Refresh feeds** and **Fetch all feeds now**, `410 Gone` stops checks until your host refreshes all sources, and when three fetches in a row end at the same public address through permanent redirects, a source moves there itself only within the same site (same host, `https` upgrade, or `www.`). Other addresses are shown on the source with **Use the new address**, for the subscriber's own subscription or an owner's household listing. A moved source starts fresh and joins any existing source at that address. After downtime, scheduled checks catch up 60 sources a minute, most overdue first.

Search what you saved. The search box on Saved for later finds stories by their title, the text you saved, and your highlights and notes, says which of those matched, and shows a short excerpt with the words marked. Accents and case are ignored and word beginnings count. Search is private to each member. On the 200,000-story test household it answers in 1 to 8 ms.

Turn on a morning edition under Your account: a short daily page of what arrived since your last edition, a few stories from each of your groups picked by the sources you save from and open, and then "That's everything." Choose when a new edition starts, in your display time zone, and which groups it draws from. Editions are made when you open them; nothing is emailed.

Mute words and phrases. Stories whose headline, and optionally summary, contains a muted word leave your reading pages, groups, household table, followed-story updates and morning edition, everywhere or only in the sources and groups you choose. Matching ignores case and works on whole words in any script. Each shelf says how many stories it hid and links to them. Up to 50 per member.

The reading shelf connection page lists what a reading token can do. Reading tokens now hold scopes, using Comfylib's shared API scopes: every existing and new token holds Read shelves (`read`), so Overlook and scripts keep working with the tokens they have. A request with an unrecognized token now gets `error="invalid_token"` in its 401 challenge, a token lacking a route's scope gets 403 with `error="insufficient_scope"`, and the reading-shelf endpoint answers `HEAD` as well as `GET`. Creating or replacing a reading token now asks for your current password. As before, changing or resetting a password, including with `tidings set-password`, or suspending an account revokes that member's token.

Web addresses are now checked by the same rules in every Comfyware app. Tidings now also refuses addresses on the reserved .test, .example, .invalid and .onion names and numeric host forms that some resolvers read as IP addresses, and a source that redirects into a private network is no longer followed there. A source or link on an internationalized domain name is stored in its punycode form. A source already at one of the refused addresses shows a fetch error after the upgrade; remove it or move it to a public address.

Back up your data directory before upgrading. The upgrade takes the database from schema 18 to schema 23 in one step. Schemas 19 to 21 add shared stories, highlights and notes, and podcast episodes with listening positions. Schema 22 gives existing reading tokens the `read` scope. Schema 23 adds indexes for the Saved and Skipped shelves, fetch-politeness columns to sources, a full-text index of each member's saved stories, highlights and notes, built during the upgrade, morning edition settings, and muted words.

This release uses Comfylib 0.15.0 and updates golang.org/x/net to 0.64.0 and go-jose to 4.1.6 for reported vulnerabilities, including ones reachable through ComfySSO sign-in.

## 0.19.0

Follow a developing story for two weeks. The Following shelf groups its original coverage and possible follow-ups and counts unread updates. Download a selection of your saved stories as an EPUB.

Source pages let you follow or unfollow a feed and set tags and phrase rules. Choose a wider reading layout, and read the feed excerpt when a publisher blocks the full-story fetch.

Run `tidings rehearse-restore` to check a backup through the restore and upgrade process. Back up your data directory before upgrading to schema 18.

This release uses Comfylib 0.13.0.

## 0.18.0

Mute phrases for a single source using words in the headline and feed excerpt. Search and Saved keep those stories available.

Search by reading status, move between stories in the same shelf, or connect your Unread and Saved shelves to Overlook.

## 0.17.0

Owners can set a custom lifetime when creating a single-use invitation. The default is seven days, and a blank expiry or zero means no expiry. Links issued before the upgrade keep their original deadlines.

This release uses Comfylib 0.12.0.

## 0.16.0

- Interest matches now considers publisher tags and subjects, headlines, feed text, and your own cached full articles. Related wording can match, and repeated reads and saves help surface relevant stories across sources.
- Add private **Muted topics** to hide matching stories and their known copies from reading shelves while keeping the sources. Search can find stories by publisher topic, and saved stories stay accessible.
- The SSH reader contributes the same opening signals as the browser and observes its muted topics. The Gentoo `ssh` USE flag controls the listener, and the installed manual and Info guide include setup examples.

Schema 13 stores publisher topics and account mutes. Back up the stopped data directory before upgrading. Topic metadata fills in as feeds refresh.

## 0.15.1

- Search stories from the reading navigation. Optional automatic full-story fetching makes the reading copy available from the same shelf.
- Likely repeat coverage can be grouped across publishers. Each group's other sources remain available alongside the selected story.
- Interest matches can adapt to what you read, save, and skip. Configure SearXNG, Brave Search, or Kagi for feed discovery.
- An optional [SSH reader](ssh.md) opens Unread, Saved, All Stories, and Interest Matches. Reading, saving, and skipping use the same account state as the browser.
- Optional ComfySSO sign-in can link an existing account through the browser.

This release uses Comfylib 0.11.0. Back up the stopped data directory before upgrading. Schemas 11 and 12 add reading-interest data and support story groups across publishers.

## 0.14.0

- **Interest matches** replaces For You and uses your saved phrases to find relevant stories and suggested sources. Skipping hides a story and its known copies. Repeated skips modestly lower related matches.
- Suggested sources filters as you type. Opening a story, skipping it, or marking it read keeps your place on the same shelf.
- Likely repeats from the same feed appear together, with links to the other versions.

This release uses Comfylib 0.10.0 and adds schema 10 to track story groups. Back up the data directory before upgrading.

## 0.13.0

Save a private interest under **Sources** and select it whenever you want to check for new feeds. Owners can see and test the search provider's status in **Admin**. Set `TIDINGS_SEARXNG_URL` to enable discovery.

Back up the data directory before upgrading. Tidings adds database schema 9 for saved interests.

## 0.12.0

- Open **Sources → Find feeds by interest** and enter your own search or choose
  one of your source tags. Tidings checks for working RSS and Atom feeds,
  previews recent headlines, and lets you follow several feeds at once.
- **Local News** starts with a country or territory picker and lets you search
  by city or region. The bundled catalog includes 62 local feeds across 23
  countries and territories.

Enable interest discovery by setting `TIDINGS_SEARXNG_URL` to a SearXNG
search endpoint with JSON enabled. The search service receives the terms
readers submit and an RSS keyword. The bundled catalog and direct feed
entry are available with or without a search service.

This release uses the same database schema as 0.11.0.

## 0.11.0

- Browse 907 suggested RSS and Atom feeds across 42 categories and 20
  languages, including regional publications, hobby feeds, and newsletters.
- Search by publisher or subject, select a language, hide sources you already
  follow, or preview five recent headlines before following a source.
- Sources suggests publishers based on your follows, tags, saves, and skips.
  **For You** uses the same reading signals to surface up to 12 recent unread
  stories and shows one copy per article link.
- Download the full directory or individual category OPML bundles. The full
  bundle imports into Tidings and preserves each source's category as a tag.

New installations display all catalog categories. Upgrades keep the existing
category choices. Owners can enable the full directory under **Admin →
Suggested sources → Enable all categories**. Version 0.11.0 uses the same
database schema as 0.10.1.

## 0.10.1

- Optional authenticator-app sign-in is available on the account page after
  the operator sets `TIDINGS_TOTP_KEY`. Members can enroll, save recovery
  codes, and choose whether to use the feature.
- An enrolled account needs an authenticator or recovery code after password
  or community sign-in. Enabling it signs out the account's other sessions.

Back up the data directory before upgrading. This release adds a database
migration for encrypted authenticator secrets and sign-in challenges.

## 0.9.3

- Restored full-text stories stay with the reader when the publisher's entry arrives on a feed refresh.
- Large reading-data downloads contain numbered JSON files that can be imported one at a time.
- The reading table keeps refresh visible and groups spacing and filters together.
- Uses Comfylib 0.7.3. No database migration is needed.

## 0.9.1

- Reading-data exports restore correctly for sources whose topic migration produced thirteen tags. All tags and their order are kept.
- Sources accept up to thirteen tags when adding, editing and importing. Unicode tags that fit the character limits also fit the input byte limit. Invalid or excessive tags are rejected before storage changes.
- Color palettes keep Tidings' fonts and heading weights.
- Uses Comfylib 0.7.2. No database migration is needed.

## 0.9.0

- **Save for later** replaces **Set aside**.
- New: **Skip** a story that is not for you. It leaves Unread, All stories and
  group shelves without being marked read or saved. Undo it under **Skipped
  stories**, below the shelves. Saving a skipped story brings it back. The
  keyboard shortcut is `x`.
- Topics are gone; tags are how you organize sources. Each source's topic is
  now its first tag, and the first tag shows on each story. Tags keep the order
  you type. Old links to a Topic filter open the matching Tag filter.
- Search and the Tag and Source filters sit behind **Filter**, which opens by
  itself when a filter is on.
- Fetch progress shows on **Sources**, and on the reading table only while your
  own refresh runs. Failed sources show their error in the source list.
- The article page has one main button, **Mark read and return**, plus **Save
  for later** and **Skip**.
- **Your account** holds only your own settings. Invitations, members and the
  other owner tools are under **Admin**.
- Pick System, Light or Dark and a color palette from the Account menu.
  Owners choose the site palette under **Admin → Site colors**; Sage is the
  default.
- Tidings no longer records who signs in or which stories anyone opens.
  Instance metrics show site health instead: requests, errors and response
  times per kind of page, plus failed sign-ins, rate-limited attempts and
  rejected invitation links.
- Larger text and buttons, a Copy button for invitation links, and plain error
  pages.
- Size limits are shown in binary units: OPML files up to 1 MiB, reading-data
  files up to 16 MiB.

Operators:

- Migrates to schema 7. It adds the skip marker and tag order, and turns each
  personal and household topic into the source's first tag. Topic columns stay
  but are no longer read. Backups from schema 2 to 6 still restore.
- A topic is never dropped: a source that had 12 tags keeps all 13. Saving its
  tags again asks the member to remove one.
- A tag-based feed group gains a source whose old topic matches the group's tag.
- Old exports and OPML folders import as first tags. New exports set
  `category` to the first tag, and include `"skipped": true` only for skipped
  stories, so earlier versions still import them.
- Upgrading deletes the per-account sign-in and story-open records kept by
  0.7.0 and 0.8.0, including in restored backups.
- Requires Comfylib 0.7.1, which provides site-health metrics, the shared
  color tokens, palettes and theme picker, error pages, and the password rule
  (12 or more characters, at most 72 bytes).
- Saved theme choices carry over. The owner's palette is stored in a new
  `site_palette` table.

## 0.8.0

- Choose your timezone under **Your account → Times and dates**. UTC is the
  default. **Use this device's timezone** fills the field when JavaScript is on;
  nothing is saved until you choose **Save timezone**.
- Dates on pages follow your choice. The metrics page keeps its reporting days
  in UTC.

Operators:

- Requires Comfylib 0.6.0. Startup adds a separate table for display
  preferences. The database schema and export format are unchanged.
- Stored timestamps and API responses stay in UTC.

## 0.7.0

- The owner metrics page uses the dashboard shared by the Comfyware apps.
- Only owners can open it. It showed seven days of sign-ins and story opens per
  account. (Removed in the next release.)

Operators:

- Requires Comfylib 0.5.0, which adds its own versioned tables. The Tidings
  schema is unchanged and existing backups remain supported.
- Activity was kept for 90 days and deleted with its account. No IP addresses
  or browser identifiers were recorded.

## 0.6.0

- Owners get an instance metrics page with member, source, story and storage
  totals, plus backup status and configured Comfyware connections. It works
  without JavaScript.

Operators:

- Sign-in rate limits use the shared Comfylib implementation with the same
  budget as before.
- No database migration.

## 0.5.4

- Owners get an **Admin** link in the main navigation and an Admin page for
  household sources, members and backup status.

Operators:

- Uses Comfylib 0.3.0 for suite helpers, styles and browser controls, and the
  separate Comfylib OIDC 0.1.0 module for community sign-in.
- No database migration.

## 0.5.1

Operators:

- OpenRC and Docker Compose now pass the optional app navigation and community
  sign-in settings to the service. Both stay off by default.

## 0.5.0

- An optional **Apps** menu links to your other Comfyware apps.
- Optional community sign-in with OpenID Connect. You link it to an existing
  account yourself; accounts are never created or matched by email address.
  Local passwords keep working.
- Choose comfortable or compact story spacing.
- Older and newer page links stay stable while new stories arrive.

Operators:

- Requires Go 1.26.11 or newer to build, and Comfylib 0.2.0.
- Configuring community sign-in adds a table for identity links. See
  [Comfyware connections](suite.md).
- Updates golang.org/x/crypto to 0.59.0 and golang.org/x/net. Refuses dangling
  configuration symlinks.

## 0.4.2

Operators:

- Shipped service configuration uses `KEY="value"` for every setting. Existing
  files keep working and are preserved on upgrade.
- No database migration.

## 0.4.1

- The town crier replaces the bell in browser tabs and the header.
- **Get full story** works with more publishers, including some that refused
  the previous TLS settings or returned HTTP 406.
- Download errors say what went wrong: an HTTP error, a timeout, a size limit or
  an extraction failure. The existing story stays readable.

Operators:

- Server logs record failure details without query strings or response bodies.
- No database migration.

## 0.4.0

- Stories keep their headings, links, lists, quotations, tables and code.
- **Get full story** downloads the article from the publisher. Your copy is
  yours and travels with your export.
- Known tracking fields such as `utm_source` are removed from article links.
- Optional keyboard shortcuts, off by default.
- Sources are checked between every five minutes and once a day, depending on
  how often they publish.
- A saved theme applies before the page appears, so pages no longer flash.

Operators:

- Migrates to schema 5. Each feed is fetched in full once after the upgrade;
  reading state is kept.

## 0.3.1

- Turning on feed images fills in images for stories fetched by older versions.

## 0.3.0

- Set up the first owner in the browser with `tidings setup`.
- New and imported sources fetch right away, with live progress.
- Owners can turn on feed images. Tidings fetches and caches them, so readers'
  browsers never contact the publisher.
- Roomier story cards.

Operators:

- `create-owner` and `set-password` prompt twice with hidden input by default,
  and accept `--password-stdin`, `--password-file` and `--data-dir`. Changing a
  password signs out that account's other sessions.
- Migrates to schema 4 with feed images off.

## 0.2.0

- Invitations have their own page. Links use the configured public address and
  are shown once.
- Owners can choose **Fetch all feeds now** to check every source immediately.
- Owners choose which suggested-source categories members see. All start off.
  News, science, culture, food, sports and nature join AI, tech and infosec.

Operators:

- Fixes OpenRC passing plain assignments to the service.
- Migrates to schema 3. Schema 2 backups still restore; restore one to return to
  0.1.0.

## 0.1.0

The first public release.

- RSS and Atom sources, tags, feed groups and an optional household table.
- Personal reading state, saved stories, OPML import and export, and JSON
  export and import.
- Automatic and manual verified backups, restore, and account recovery.

Operators:

- Linux amd64 and arm64 archives, Debian packages, container images and a
  Gentoo overlay. The native port is 8085.

[Installation](releases.md) · [Containers](containers.md) · [Hosting](deployment.md) · [Backups](automatic-backups.md)
