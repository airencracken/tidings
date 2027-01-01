# Tidings

<img src="docs/images/town-crier.png" alt="Tidings’ town crier with a bell and scroll" width="144" height="152" align="right">

A quiet RSS, Atom and JSON Feed reader for you and your people. Follow the writers and
sites you choose, read a finite page, save something for later, and put it down.

Tidings is part of Comfyware. It is one Go program with a SQLite database. One
installation serves a household. Each member has their own subscriptions, tags,
feed groups, saved stories and reading state.

<br clear="right">

[Comfyware](https://comfyware.org/) · [Project page](https://comfyware.org/tidings/) · [Help and bugs](https://github.com/airencracken/tidings/issues)

Current release: **[0.38.0](https://github.com/airencracken/tidings/releases/tag/v0.38.0)** · [What's new](docs/release-notes.md)

## Install

Choose a [Linux archive or Debian package](docs/releases.md),
[Docker Compose](docs/containers.md), or the
[Comfyware Gentoo overlay](https://github.com/airencracken/comfyware#add-the-overlay).
Then read the [hosting guide](docs/deployment.md) and
[backups and recovery](docs/automatic-backups.md) before you invite anyone.

## Try the demo

```sh
make demo            # or: make demo PORT=9000
```

Open **http://127.0.0.1:8085** and sign in as **demo** (the owner), **freya** or
**jules**. The password for all three is **demo-password**. The demo uses
offline sample feeds and a temporary database, and ignores `TIDINGS_*`
settings. Press Ctrl-C to stop it and delete everything.

## Build from source

You need Go 1.26.12 or later on 1.26, or 1.27.5 or later on 1.27; earlier
releases have standard library vulnerabilities. There is no JavaScript build
step and no database server.

```sh
make build
./bin/tidings create-owner --username yourname
./bin/tidings serve
```

Open **http://127.0.0.1:8085** and sign in. To set up the first owner in the
browser instead, see [setup](docs/setup.md).

## Reading

Add sources under **Sources**: paste an RSS, Atom or JSON Feed address, find a feed from a
website address, browse suggested sources by category, or import an OPML file.
When your host enables interest search, **Find feeds by interest** lets you
enter any topic or start from one of your source tags. Include a place or
language in your search to narrow it. You can preview a feed’s recent headlines
before following it. Save a search in your personal Sources view to run it
again later. Saved searches are private and run when you choose them.
Search the catalog by publisher, subject, or feed address, filter by language
or hide sources you already follow. Preview a publisher's recent headlines
from its feed before following. Sources picked from your own reading are on
**Discover**.
The **Newsletters** category collects public issues and link roundups you
can follow in Tidings.
In **Local News**, choose a country or territory, then search by city or
region. The choice applies to the current catalog view and uses no device
location. You can add a local outlet by its website or feed address.

Open **Discover** to find new sources in one place. With no search, it
starts with **Sites your sources cite**: the sites most linked from the last
month of stories in your feeds, each with **Check for a feed**. Next come
**Sites that keep coming up** on front pages such as Hacker News, if
the owner turned on [Front pages](#front-pages). Below come
directory sources, ranked by a mix of what you read and what you follow.
The small network that finds topics compares each one, on your server, with
the stories you opened, read or saved in the last month, with what you read
from each of your sources, and with the sources themselves. The words those
stories share count too. So if you only open the space stories on a general
news site, you are shown space sources. With little reading history yet, the
sources you follow stand in. Household sources count if you joined them. A
source you mostly skip is left out, and the stories you skip count against a
suggestion. Each source says which of yours it is close to, such as "Close
to Krebs on Security", how often it posts, and a few recent
headlines. Collections and local news are at the bottom.

Your reading is matched on your server for each visit. It is never sent
anywhere, and other members never see it. Only the [Front pages](#front-pages)
shelf stores what it picked for you, for about a week.

Each directory source has a profile: the words its stories use most, how
often it posts and a few headlines. Your server keeps these up to date
itself. It checks one directory feed about once a minute, so each source is
checked about once a week, only in the categories the owner shows members,
and keeps each source's newest 60 stories across checks so a feed that lists
only ten items still builds a full profile. A source someone on the server
follows uses the stories Tidings already has, with no extra request. Cards
show the date of each profile. Showing Discover itself contacts no
publisher. The owner can turn the checks off under **Admin**, **Directory
profiles**; Discover then uses the profiles that came with the release and
any the server made before.

Search the directory by topic or publisher; a topic also matches the words a
source's stories use, not only its description. Results start in English
and leave out your current subscriptions. Pick another language or **All
languages** to broaden the search. From a personal subscription, choose
**Find similar sources** to find directory sources whose stories use the
same words as its recent stories.

**See who a site reads** finds the sites a writer you like reads
themselves. Give it a website, or choose one of the sources you read most,
and Tidings looks there for a published blogroll: an OPML file the site
announces, or a page such as "Blogroll" or "Sites I read". You get the sites
you don't follow yet, and can look at their headlines before following any.
A source's own page has the same button, **Sites they read**. Tidings asks
only when you press the button, makes at most six requests, and stores
nothing about the lookup.

**See today's headlines** on a card fetches that one feed and shows its
newest stories and how often it posts now. To compare, choose up to six
results and **Compare headlines** before following.

**Try for two weeks** follows the selected sources as a trial. Their stories
arrive like any others, and **Sources** shows when each trial ends. For
its last three days the reading view reminds you, with **Keep** and
**Unfollow now**. Choose **Keep** to follow a source for good. Otherwise Tidings unfollows it when the two
weeks are up, keeps the stories you saved, and lists it under **Trials that
ended** for two more weeks in case you want it back. A reading-data export
marks trials, and a restore keeps their end dates.

For sites outside the directory, expand **Find feeds on websites you like**
and paste one website, article or feed address per line. Tidings checks those
sites directly. Uncheck any results you want to skip, optionally add tags,
then **Follow selected** to add them to your personal subscriptions.
Neither directory search nor website lookup needs a search provider.
If one is configured, **Search the web** sends your query to that provider
only when you choose it.

On **Sources**, filter subscriptions by name, address or tag, or select
**Needs attention** for failed checks and pending moves. Open a collection
in **Suggested sources**, uncheck any publishers you don't want and choose
**Follow selected**. New subscriptions get the collection tag and their
catalog category. Existing tags stay as you set them. The catalog gives
priority to English and the languages of sources you already follow.
Choose a language explicitly to see only that language.

New sources fetch right away. After that, Tidings checks each source on its own
schedule, set by how often it published over the last two weeks: about four
times per average gap between its stories, from every ten minutes to every
hour. A source that published nothing in two weeks is checked less often, down
to every six hours. A publisher that asks for longer waits gets them. **Refresh feeds** checks your sources now, skipping any checked
in the last five minutes.

Tidings fetches politely. It sends each source's `ETag` and `Last-Modified`
back so unchanged feeds answer with a short `304`, checks at most one feed per
publisher at a time, and spreads checks out so sources added together do not
stay in step. A source that keeps failing is tried less often, from a few
minutes up to every six hours, and its error says how long Tidings is waiting.
When a publisher answers `Retry-After`, no refresh checks before that time.
`410 Gone` stops checks until your host refreshes all sources. When three
fetches in a row end at the same public address through permanent redirects
only, Tidings switches to that address itself only if it is on the same site:
the same host, `http` upgraded to `https`, or a `www.` prefix added or dropped.
For any other address it keeps checking the old one and shows the new address
on the source, with **Use the new address**. A subscriber accepts it for their
own subscription, and an owner for the household table. A new address starts
fresh, without the old title or validators, and joins an existing source with
that address rather than making a second one.

To see whether Tidings is getting everything, open **Fetching** from
**Sources**. It lists your sources and the household's, worst first, with
whether checks succeed, how often each is checked, a bar for each of the last
14 days of stories, and a health name in words: **Stopped**, **Failing**,
**May miss stories**, **Skips items**, **Full stories cut short**, **Quiet**
or **Healthy**. A source *may miss stories* when a check finds every item in
its feed new: more may have come and gone since the check before, so Tidings
checks it again sooner, within a quarter of the time the feed took to fill.
A story the feed lists again under a new identifier, at a link Tidings
already has, is not new for this or for the posting rate.
If that keeps happening the feed lists too few items, and the publisher may
offer a fuller one. **Needs attention** narrows the list to the sources with
a problem. A source's page lists its last 20 checks: when, what came back,
how many items the feed listed, how many Tidings could not use, the size and
how long it took. Tidings keeps each source's last 50 checks and nothing
about who asked for a check or who follows a source. The owner sees other
members' private sources only as a count, never by name.

The reading table shows a finite page of stories, newest first. There are no
unread counts. Open **Search** in the main navigation to find stories by title,
publisher topic, article text, or source. Use **Reading status** to limit results
to unread, read, saved, or skipped stories. **Filter** narrows the current shelf
by text, subscription tag, or source.

**Worth a look** is one short list of at most 12 stories. Some are about your
interests, from sources you follow. Up to six are from places you don't follow:

- stories about your interests, or from sources close to yours, out of the
  directory feeds this server already checks once a week
- articles that two or more of your sources linked to in the last week
- front page stories about your interests, if the owner turned front pages on

Each story says why it is there, and the ones from elsewhere have **Follow this
source**. The list is made on your server from stories it already has, and
making it contacts nobody. It can be short or empty. Opening it marks nothing as
read.

Every interest gets a story before any gets a second one, and up to three places
are kept for stories the words alone would miss. Sources whose stories you open
or save come higher, and ones you skip come lower. That uses only your own
reading, from five stories on, and changes nobody else's list. **Less like
this** is about the subject and doesn't count against the source.

Add interests such as “landscape photography” under the list. Tidings looks for
the words, and a small neural network looks for stories on the same subject in
other words. It reads English. If a word has two meanings, open **Which
meaning?** and add a word or two, such as “buildings” for “architecture”. Then
only stories close to those words count. Topics that keep coming up in what you
open or save can add a few more stories, and you can save the ones you want to
keep under **Topics from your reading**. The SSH reader still lists **Interest
matches**, which go by words alone.

**Less like this** takes a story off this list. Up to ten others much like it go
too, and ones that are a bit like it come lower. Only this list changes: your
other pages, what is unread and the sources you follow stay the same. You can
also leave out a whole source. **Undo** is right there, and your choices stay on
a page of their own where you can undo any of them. **Skip** leaves out just the one story. All of it is private to you.

Under the same list, add a **Muted topic** such as “sports” to hide
matching stories and their known versions from your reading shelves. Mutes
check words or phrases in publisher topics, headlines and the section names in
a story's link, so muting “sports” also hides a story filed under
`/sport/cricket/` or labeled “Sport” whose headline never says so. Words
match in singular or plural. If a publisher gives neither a topic nor a
section and the headline uses different wording, you can mute a more specific
phrase. Search, Saved, and direct story links remain available. Mutes are
private to your account and leave your subscriptions and reading state intact.

Tidings learns abbreviations from your own sources. When at least two of them
spell one out, as in “electric vehicle (EV)”, an interest or a muted topic
matches both forms. The short form has to be in capitals, so “WHO” is not “who”.
If your sources give one two meanings, Tidings leaves it alone.

For a story that never names a muted topic up front, choose **Also hide stories
that seem to be about this** next to the topic. It is off until you do. Tidings
looks at your stories that name the topic, learns which words go with it, and
hides other stories that use at least three of them. It needs ten stories that
name the topic first, and says so when there are too few. It will get some wrong,
more so for a broad topic. The page of hidden stories shows the words that gave
each one away, and **Bring back** returns a story for good. Stories you saved are
never hidden this way, and Search still finds everything.

Your saved interests also match the directory sources on **Discover**.
If a search provider is configured, use Find feeds on an interest to look for
more sources.
Opening a story does not mark it read; choose **Mark read** or **Mark read and
return** when you are done. **Save for later** keeps a story on its own shelf.
**Skip** a story that is not for you: it leaves your shelves without being
marked read, and **Skipped stories** lets you bring it back.

Tidings groups likely repeats across publishers when they appear within three
days. It checks cleaned article links, close headline matches, and shared
passages that support both headlines. It also compares the words of each
headline and the feed's own summary, giving most weight to words few recent
stories use, such as names and places, so coverage worded differently by each
publisher still groups. Members' fetched full articles are never used, so
grouping is the same for everyone in the household. Headlines that name
different numbers, different days or months, or the same two parties in
opposite roles ("Arsenal beat Chelsea" and "Chelsea beat Arsenal"), or where
one denies what the other reports, are kept apart. Two headlines from one
source that share a leading label, such as "Morning briefing:", are compared
by what follows it. A grouped story appears once, as a stacked card that says how many
sources covered it and lists the other headlines and publishers; past three,
the rest fold under **more**. Marking a story read takes its
group off Unread, and skipping it hides the group from the reading shelves.
Search still includes skipped stories and Saved keeps each bookmarked edition.
Upgrading rechecks the latest 4,000 stored entries for groups.

Stories keep their headings, links, lists, quotations, tables, footnotes and
code. Tidings cleans the publisher's markup before showing it and removes
known tracking fields such as `utm_source` from links. An embedded video,
audio player or other embed becomes a link to it, such as "Video on
youtube.com". With feed images off, each picture leaves a link carrying its
description instead. When a feed has only an excerpt, **Get
full story** downloads the article and keeps a private copy for you.
Under **Your account → Reading preferences**, you can also have Tidings
fetch the full story whenever you open one. The feed’s copy shows at once and
the full story replaces it when it arrives, or waits behind **Show the full
story** if you have already started reading. If the publisher cannot return a
full story, the feed copy stays.

Tidings tells you when you have not got the whole story. Many publishers send
readers who are not signed in only a story's opening; when the page itself
says the story is longer, or marks it for subscribers, the end of the text
says **This is only the opening**, how much arrived, and links to the rest on
the publisher's site. A feed copy that ends like a summary, with an
ellipsis or a "Continue reading" link, says **This is the feed's summary** at
its end instead. A story with neither note is the whole story.
Subscription pitches ("Subscribe now") are left out of fetched text. A story
the publisher splits into parts around ads is fetched as one story. When a
source's recent full stories all arrived cut short or were refused, its
stories carry an **Opening only** or **Summary only** label on the shelves and
its source page explains why; one whole story clears the label. When a website
refuses a second story, opening its stories stops asking for ten minutes, then
longer if it keeps refusing, up to six hours. Its own `Retry-After` is honored,
one success starts afresh, and **Get full story** always tries. Tidings
records only how each fetch went for the source, not who fetched it.

When you reach the end of a story and it has been on screen for a few
seconds, Tidings marks it read and says so at the foot of the page, with
**Mark unread** beside it to undo that without leaving the story. Time in a
background tab does not count. Turn this off under **Reading preferences**
with **Mark a story read when I reach its end**. Shelves have no button that
marks a whole page read; mark stories one at a time, or a whole story group
with **Mark all versions read**.

Use **Previous story** and **Next story** at the end of an article to move
through the shelf or search results you opened it from. The back link still
returns to the story’s position in that list.

To show your Unread or Saved shelf in Overlook, press **Connect** in Overlook
and allow it in Tidings with your current password. Nothing needs copying.
You have one reading token, so connecting replaces any token you already use,
and the approval page says so first. Connecting needs a
secure connection, as described below. If a proxy limits which paths reach Tidings, let
`/connect` and `/connect/` through.

To copy a token yourself, open **Account → Reading
preferences → Connect your reading shelf to Overlook**. Enter your current
password, create a reading token and copy it into your private Overlook
configuration. Tidings shows the token once. Use the same page to replace or
revoke it. A password change, a password reset with `tidings set-password`, or
account suspension also revokes it.

A reading token holds permissions, called scopes, and the connection page
lists them. Today there is one, **Read shelves** (`read`), and every reading
token holds it, including tokens created before scopes existed. It covers the
titles, sources and dates on your shelves, which stories you have opened, and
who sent you a story with their note. A token made before Tidings asked about
senders and notes was not approved for them, so it goes on reading only the
shelves until you connect again or create a new one. Without a
token the endpoint answers 401 with `WWW-Authenticate: Bearer realm="Tidings
reading shelf"`; a token Tidings does not recognize adds
`error="invalid_token"`, and a token lacking a route's scope gets 403 with
`error="insufficient_scope"` and the scope it needs.

Tidings accepts a reading token only over a secure connection: HTTPS, a
request from the same machine, or a proxy listed in `TIDINGS_TRUSTED_PROXIES`
whose `X-Forwarded-Proto` header says `https`. The header is ignored from any
other address, and refused if any value in it is not `https`. With
`TIDINGS_HOME_HTTP`, plain HTTP between addresses on your home network is
accepted too.

The read-only endpoint accepts a bearer token and returns JSON. Choose
`shelf=unread`, `shelf=saved` or `shelf=shared` (From your people, where `read`
means you have opened the story; `for-you` below adds notes and senders). Save an
`Authorization: Bearer tds_…` line in a private file before using curl.

```sh
curl -fsS -H @"$HOME/.config/tidings/reading-headers" \
  'https://tidings.example.org/api/v1/reading-shelf?shelf=saved&limit=8'
```

`GET /api/v1/for-you` lists stories others in your household sent you that you
have not opened or dismissed, newest first, for Overlook's Today page. Its one
parameter is `limit`, from 1 to 20 (10 without it):

```json
{
  "items": [
    {"kind": "story", "id": 7, "page_id": 1204, "from": "sam",
     "text": "You would like this one.", "about": "The quiet work of repairing a radio",
     "at": "2026-12-28T10:15:00Z"}
  ],
  "more": false
}
```

The story is at `/story/PAGE_ID`. `text` is the note, at most 280 characters of
plain text on one line. Reading the list marks nothing as opened. After 14 days
a story waits only on From your people. A token made before senders and notes
could be read gets 403 with `"error": "approval_needed"`.

`GET /api/v1/search?q=TEXT` finds what the story search page finds, newest
first: every story you can open that has all the words, whether read, saved,
skipped or muted. `q` is at most 16 words and 300 bytes, and `limit` works as
above. The reply has the same shape; `from` is the source, `about` the title and
`text` up to 280 characters around the first word that matched. Searching marks
nothing, and an older token gets the same 403. Tidings does not log or keep
what you search for. A reverse proxy may write addresses, `q` included, to its
access log; see that proxy's settings.

`GET /api/v1/shared` lists the stories you sent or were sent between two times,
newest first. Overlook's Sunday paper asks for one week. `from` and `until` are times with a UTC offset, such as
`2026-12-20T08:00:00Z`, at most 8 days apart; `until` itself is not included.
`limit` is 1 to 20, 20 without it. Anything else answers 400.

The reply has the shape of `for-you`. `group` is the source and `excerpt` how
the story begins, up to 400 characters. For a story you sent, `from` is you and
`to` names the people. It never says who opened, read, saved or dismissed
anything, or who else was sent a story sent to you. Reading the list marks
nothing, and an older token gets the same 403.

Keyboard shortcuts are off by default. Turn them on under **Your account →
Reading preferences**, where the shortcut guide lives: `j` and `k` move between
stories, Enter opens one, `m` marks it read, `s` saves it for later, `x` skips
it, `/` searches and `?` shows the guide. Leave them off if a
browser extension already uses these keys.

Choose your timezone under **Your account → Times and dates**. UTC is the
default. The Account menu sets System, Light or Dark and a color palette for
this browser.

Open **Layout** on the reading table to choose Standard, Wide or Full width.
Page width follows your account. Story spacing stays with this browser,
and open articles keep their own reading width.

## Topics

Many publishers do not say what their stories are about. Tidings works it out
for those, from a list of 49 topics, and shows it on the story as its guess. A
small neural network that comes with Tidings does this on your server, and it
sends nothing anywhere.

Guessed topics work like a publisher's own in your interests, search and
reading dashboard. A muted topic only hides a story when Tidings is very sure.
When the publisher sends topics, those are used instead.

Open **Correct topics** on a story to choose better ones, or none. Your choice
counts for you only. **Review names and topics** lists your corrections, and
you can download them to train the network again.

## In the news

**In the news** lists the people, organizations, places and things that
two or more of your sources wrote about in the last day or week. A name that
stories only mention in passing is left out. Names that
come up more than usual come first, in columns for people, organizations, and
things and places. Small bars show the last two weeks. Open a name for its
stories and the names it comes up with, or to add it to your interests. Every story lists its own under **In this story**.

Open a name to see its stories. **From small sites** shows up to three pages
from the small sites in [Wander](#wander) with that name in their title, and
**Follow the trail** leads on from each. Sites you follow or turned down stay
out, and your muted topics apply. Tidings goes by the word alone, so "Amazon"
can lead to the river.

Tidings finds names with a small neural network and a few rules. Both are
part of the program and run on your server, so no story is sent anywhere. They
read English, and they make mistakes. Under **Correct names** you can say what
a name is, that it isn't one, or that it's the same as another. You can also
add one that was missed. Corrections apply to all your stories at once, and
only for you.

**Review names** shows the names Tidings is least sure of and every correction
you made. You can undo them, or download them to
[train the network again](internal/names/README.md).

## Link radar

Open **Link radar** from the reading shelves for the articles your sources
cite. Check the last day, week or 30 days, search by keyword or look only
at references in saved stories. Each result links back to the stories
that mentioned it. Links from more distinct publishing domains come first,
then links from saved stories and matches to your interests.

Choose **Sites to follow** to group links by site and hide the ones you
already follow. It also leaves out large news outlets and places everyone
links to, such as YouTube, GitHub and Wikipedia. Blogs on Substack, Medium
and similar hosts are listed one by one. Pick up to six sites and **Compare feeds**
to see recent headlines and subscribe. Sites can appear here even if
they aren't in the catalog. No search provider is needed.

The ranking runs locally on the latest 500 eligible feed stories in the
period, including the household table if enabled. It respects skips and
mutes. Tidings uses the story link and named links near the start of the
feed copy, up to 16 per story. It contacts sites for feed previews only
when you request a check.

## Front pages

Front pages are off until the owner turns them on under **Admin**, **Front
pages**, because your server then contacts the sites below.

**Front pages** on the reading shelves offers a few stories a day from Hacker
News, Lobsters, Tildes, Bear Blog, Pinboard, Arts & Letters Daily and
Longreads. Stories join through the day, newest first, and one that is on
the shelf stays where it is, so nothing reshuffles while you read. A day has
up to eight stories close to your reading, each with the reason, and at most
three for the same one. Room for one
more opens every three hours, so the morning does not use it all; one that
fits very well and is climbing fast does not have to wait. Stories added since
your last look are marked **New**.

A day settles at noon UTC the day after. Then late stories fill any room left,
the two most upvoted join whatever they are about, and the day no longer
changes. A Hacker News story needs 100 points to count, or while the day is
open 40 points and 10 more an hour. A Tildes story needs 10 votes. Stories you
already get from your sources are left
out, and so are your muted topics and words. **Save for later** keeps a story
on your Saved shelf. The last seven days are shown.

**Sites that keep coming up**, also on **Discover**, suggests sites to follow.
A site has to reach a front page in at least four of the last twelve months,
so one busy week does not count, and it needs a feed with a story from the
last year. Large news outlets and hosts shared by many people, such as GitHub
and YouTube, are left out. Choose **Not for me** to stop seeing a site.

No account is needed. While front pages are on, your server asks
Hacker News' search, at `hn.algolia.com`, about once an hour. It reads the
public feeds of Lobsters and Tildes every hour and the others every six hours. It also visits the sites that keep coming back,
to look for a feed. A new server first reads the last year from Hacker News,
over about an hour. The others only offer their current stories, so their
history starts with your server. The stories take about 3 MiB.

Stories are chosen on your server. Your reading is not sent anywhere. What was
picked for you, with its reason, is deleted after about a week, or when you
clear your reading history. Turning front pages off again stops
all of these requests.

## Wander

**Wander**, on **Discover**, shows one page at a time from a small site you
don't follow. **Another** goes to the next. Sites that your sources recommend
or link to, or that match your interests, take turns, and every third one is a
surprise. You get your own order each day, and nothing about where you went is
stored.

**Follow the trail** shows who recommends or links to a site, and whom it
recommends or links to in turn. Each site you pick opens below the last, so you
can go back up and take another way. A recommendation is a site someone lists
as reading. A link is only a link, and not always praise.

**Send to someone** passes the page to others in your household, as
[any story](#from-your-people). Tidings gets the page from the site once, so
they can read it there. It doesn't go on your Saved shelf, and is deleted once
the people you sent it to are done with it. If the site won't give Tidings the
page, they get its link.

**Hide this site** works at once, for you alone, and also keeps the site out of
**Sites that keep coming up**. Bring it back under **Sites you turned down** at
the bottom of the page. Your muted topics and words apply here too.

The sites and links come with each version of Tidings, and opening Wander
contacts nobody. To keep them current, the owner can turn on **Small sites in
Wander** under **Admin**. It is off until then, because your server contacts
each site, about once a week. That brings in the newest pages. It also leaves
out a site that has not answered for about a month, now leads somewhere else,
is no longer in English, is full of gambling or other spam, or has become about
something else. A site has to look changed twice, a day apart. Tidings keeps
checking, so one that recovers comes back. **Admin** lists what is left out and
why. A takeover that keeps a site's name and stays near its subject can still
slip through; hide it if you see one.

The same setting lets Wander grow. Tidings notes which sites your sources'
stories linked to in the last six months, and looks at about one new site a
minute. It asks for the home page and the feed only, never for the address in a
story, since links in newsletters can be made to unsubscribe or sign you in. A
site is added if it has a feed in English with a story from the last four
months, posts no more than about six times a week, passes the checks above, and
reads as if one person writes it. That last rule is strict, so good sites are
missed too. Each member only sees sites that their own sources link to, so
nobody can tell from Wander what someone else follows. **Admin** says how many
were found, not which. Unfollow a source and the sites only it led to go away.

## Feed groups and tags

Open a source by name from a story or the Sources list to see its feed address,
fetch status and follow controls. Choose **View stories** to read that source.
For sources you follow, the same page links to phrase mutes and lets you edit tags.

Open **Source rules** from a source page to preview or save keep and mute phrases. A story matches a keep phrase in its headline, publisher topics, or feed excerpt. Mutes take priority. Choose **Review unclear stories** to see items that matched neither rule when keep phrases are configured.

From **Sources**, open **Mute phrases** on a source you follow. Add phrases
such as `automatic transmission` or `dual clutch`, one per line. Tidings
matches the headline and feed excerpt for that source. Search and Saved
still let you find matching stories.

Tags are how you organize sources. Each source can have up to 13 tags; they are
case-insensitive, may contain spaces, and are at most 40 characters. Edit them
under **Sources → Edit tags**. The first tag shows on each story and names the
source's folder in OPML exports.

**Feed groups** gather sources around an interest, in one of two ways:

- **Chosen feeds:** you pick the sources. A source can be in several groups.
- **Tag-based:** every source with a given tag joins, and leaves when you remove
  the tag.

Groups only organize. They never share a source or its stories with anyone.

## Followed stories

Open a story and choose **More**, then **Follow updates**, to watch it for two weeks. The
**Following** page keeps the original story, other versions, and possible
follow-ups from sources you can open. Tidings looks for shared headline and
article details as feeds refresh. Other versions can appear in the timeline
without increasing the new-article count. You can hide a false match without
skipping it elsewhere, stop following, or renew an ended follow.

## The household table

The owner can keep a set of **Household sources**. Every account, including the
owner's, starts with the household table off. Turn it on under **Your account**
to add those stories to your reading table and a Household shelf. Read and saved
markers stay yours. Stories you saved for later are kept when you stop following.

## Highlights and notes

On a story you saved for later, select a passage and choose **Highlight
selection**, or open **Highlight a passage** and type or paste the exact words.
Add a private note if you like. Highlights show as marks in the reading copy
and in a list under the story, where you can edit the note or delete the
highlight. **Highlights** on the reading table lists them story by story.
Highlights are private to your account.

Tidings remembers each passage by its words and a little of the text around
it, so it stays in place when the article is re-rendered or rewrapped. If the
words themselves change, for example after **Get full story** replaces the feed
excerpt, the highlight is listed as not found in the current text instead of
being lost. Selecting text needs JavaScript; typing the passage and the
Highlights list work without it.

## Muted words

Open **Muted words** from the reading table to hide stories whose headline
contains a word or phrase, everywhere or only in sources and groups you choose,
and optionally when the feed's summary contains it. Matching ignores case and
works on whole words in any script, so muting "cup" hides "World Cup" but not
"cupboard"; phrases in scripts written without spaces, such as Japanese, match
anywhere in the headline. Muted stories leave your reading pages, groups,
household table, followed-story updates and morning edition, and each shelf
shows how many it hid with a link to see them. Saved, skipped and search
results still show everything. You can mute up to 50 words or phrases of up to
60 characters and 6 words each.

## Your reading

Open **Your reading** from the reading table to see what you read, open, save
and skip, by publisher topic, source and your own tags, over the last 7, 30 or
90 days or between dates you choose in your display time zone. A bar splits
what you read, saved and skipped, and a calendar shades each day by how much
you read. Each topic, source and tag gets a two-sided bar, skipped to the left
of the center line and read to the right, so the ones you skip stand out.
Point at or tab to any mark for its numbers, and open **Show as a table** under
any chart for the same figures as a table. From a topic you can save it as an interest or mute
it; from a source, open its settings; from a tag, open its shelf. Only you can
see the page: not other members and not owners. Tidings keeps a year of
history, notes only the stories you acted on yourself (not other versions
marked along with them), and forgets an action you undo. **Clear history**
deletes all of yours without changing what is read, saved or skipped.

## Morning edition

Turn on **Morning edition** under **Your account** for a short daily page of
what arrived since your last edition: a few stories from each of your groups,
and then an end. Pick the time a new edition starts, in your display time zone,
and whether it draws from every group or only the ones you choose. Stories are
picked by your own habits, the sources you save from and open, not by what
anyone else reads, and no more than one per source until each has had a turn.
The edition is made when you open it and stays the same all day; if you skip a
few days, the next one covers them, up to a week. Nothing is emailed.

## Saving any web page

**Save a web page**, next to your Saved shelf, takes the address of any public
page. Tidings fetches it once, keeps the readable text on your Saved shelf and
opens it. You can highlight, search, send, share, export and mark it read like
any other story. Its source is the site's name. It shows the day you saved
it, which orders the shelf, and the day the page says it was published, if it
says.

If Tidings cannot read the page, because the site refuses, asks for a sign-in
or sends a file, it saves the link and says why. **Get full story** tries again.
Saving a page you already have, or a story from a source you follow, opens the
one you have. A page is private to you: other members, and the owner's
dashboards, are not told that you saved it or from which site, and the server
log leaves the site out.

**Remove from saved** takes a page off your shelf. You can put it back from its
own page for a day; then Tidings deletes it. It stays longer if you highlighted
it, follow its story, have a working share link to it, or sent it to someone
who has not dismissed it or has saved it. You can keep up to 5,000 pages.

### From your phone's Share menu

On Android, open Tidings in Chrome and install it from the browser menu (**Add
to Home screen**, then **Install**). Tidings then appears in the Share menu of
other apps. Sharing a page opens **Save a web page** with the address filled in;
nothing is fetched or saved until you press **Save**. If you are signed out, it
comes back after you sign in. This needs Tidings on an HTTPS address: browsers
do not install apps from plain HTTP.

iPhones and iPads do not offer installed web apps in their Share menu. The
address `/save?url=` followed by a percent-encoded page address opens the same
form, so a shortcut in Apple's Shortcuts app that accepts a shared URL, encodes
it and opens that address should do the same job. We have not tested one.

## Searching what you saved

The search box on **Saved for later** looks through the titles of stories you
saved, the text you saved (your full-story copy when you fetched one, otherwise
the feed's text), and your highlights and notes. Each result says where it
matched, with a short excerpt. Every word must appear somewhere in the story's
saved text, highlights or notes, word beginnings count, and accents and case are
ignored, so "cafe" finds "Café" and "garden" finds "gardening". Highlights stay
searchable after you unsave a story. Search is private to your account.

## Podcasts

When a feed attaches an audio file to a story, the story page shows a player
and the episode length if the feed gives it. The audio streams from the
publisher straight to your browser. Tidings never downloads, stores or proxies
it, and it fetches nothing extra to play it. The player loads nothing until you
press play.

Tidings saves where you are in each episode while you listen, when you pause and
when you leave the page, and picks up from there next time. **Listening** on the
reading table lists the episodes you started and have not finished. Your
playback speed is saved for your account. Positions and speed belong to you
alone and are part of your personal export. Playing and resuming need
JavaScript. Choosing a speed works without it.

Tidings only accepts audio addresses that use `http` or `https` on the standard
web ports. It rejects addresses with credentials, `localhost`-style names, and
private or local IP addresses, so a feed cannot point your browser at your own
network. Story pages with an episode add `media-src https:` to their Content
Security Policy, plus the publisher's own host when the episode uses plain
HTTP. Every other page allows no media at all. Podcast hosts often send audio
through tracking and CDN redirects to other hosts, so a policy naming only the
first host would stop playback. The SSH reader shows the episode address and
length below the story.

## From your people

To pass a story to someone else in your household, open it and choose **Send
to someone**. Pick one or more people and add a short note if you like. The
story waits on their **From your people** shelf with your name, your note and
when you sent it. They can open that one story even if they do not follow its
source; nothing else from the source becomes visible to them. A quiet “new”
appears beside the shelf on the reading table until they open it.

Recipients can dismiss a story from the shelf; a dismissed story is no longer
readable through the share unless they saved it. **Stories you sent** shows
what you passed along and whether it has been opened. You can withdraw a story
until it is opened. Suspended members cannot send or receive stories, and their
shares are hidden while they are suspended. Removing a member deletes the
stories they sent and received. Turn off **Let others in my household send me
stories** under **Your account** if you would rather not receive any.


For offline reading, open **Saved for later**, expand **Download a reading
pack**, and choose up to 30 stories from that page. Tidings builds an EPUB with
a table of contents and original story links. It uses your cached full text
when available and the saved feed excerpt otherwise. Your highlights appear as
marks in each chapter, followed by the highlighted passages and your notes. You
can download another pack from the next page of your shelf.

Under **Your account** you can download your subscriptions as OPML or all your
reading data, including subscriptions, tags, groups, reading markers, text
from stories you marked, your highlights and notes, podcast listening positions
and speed, the stories you sent or received with their notes, and the share
links you made (their stories, notes and dates, never the links themselves).
Importing a file never recreates stories passed between members or share links. Small downloads are a single JSON file. For a large
ZIP download, unzip it and merge the numbered JSON files in order.
Each import supports up to 16 MiB, 10,000 marked stories, 2,000 sources and 100
groups.
Your existing choices win when they conflict. Exports never include passwords
or other members' data.

Whoever runs the server can read everything in its database.

## Share a story by link

To show a story to someone who has no account, open it and choose **Share by
link**. Choose how long the link works (1 day, 1 week, 1 month, 3 months or 1
year; 1 week unless you pick another), add a note if you like, and tick any of
your highlights on that story to include. The link is shown once, with a
**Copy link** button; Tidings keeps only a fingerprint of it, so it cannot show
it again. If you lose it, make another and revoke the first.

Whoever opens the link sees the headline, the publisher, the publication date,
your note, the highlights you chose, your username, when the link stops working
and **Read the original article**. If you fetched the full story with **Get
full story**, they see that text, cleaned the same way Tidings shows it to you;
otherwise they see the feed's own summary. When the owner has turned on
**Feed images**, the page also shows the story's picture and, on a full story,
the article's pictures, but only those Tidings already cached when a member
read the story. They come from Tidings at addresses under the link itself, so
the page still loads nothing from other sites, and a visit never makes Tidings
fetch a picture. A picture the page does not show, because feed images are
off or it is not cached yet, is a link to it instead, which the page never
loads. Nothing else about your household is shown: no other
members, groups, tags, reading state or other stories. Paste the link in
a chat and it previews with the title, source, summary and picture, but never
your note or name. The page sends no
referrer, asks search engines not to index it, and runs no script.

A link can also let people join, if you choose so when you make it. Every link
starts on **No, it only shows what you shared**.

- **They can ask, and an owner decides** is there while an owner has turned on
  **Let people ask to join**. The page ends with "Want to read here too? Ask to
  join", which opens the usual request form. The owners see whose link it was
  and which story, and nobody gets in until one of them says yes.
- **They can join straight away, without approval** is there for owners once
  one turns on **Let share links admit people without approval**, which is off
  at first, under **Admin**, **Sharing by link**. Turning it off again stops
  links already out there letting people in, and they still show the story. You
  choose how many people, from 1 to 25. Places go to whoever uses the link
  first, even if it was passed on to them, and then the link goes back to only
  showing the story. Each place is an ordinary invitation, listed under
  **Invitations** with the story's title. Revoking the link ends the places
  nobody has taken; the people who joined stay.

To preview a link in a terminal, run this command.

```sh
curl -q -fsS --proto '=https' -H 'Accept: text/plain' --config -
```

At curl's input, type `url = "https://tidings.example.org/share/CODE"` using the link
you received. Press Enter and then Ctrl+D. This keeps the link out of shell
history and command arguments. Treat it like a password.
The preview includes the story summary or an excerpt of the saved article,
the sender’s note, selected highlights and a link to the original article.

Every reason a link stops working gives the same "This link has expired or is
no longer available" page: it expired, you or the owner revoked it, the owner
turned sharing by link off, you can no longer open the story (for example after
unfollowing its source), or your account was suspended or removed. Suspension
revokes your working links for good. Changing your own password keeps your
links, because they are stories you chose to publish rather than ways to sign
in; an owner resetting your password with `tidings set-password`, the way to
recover an account, revokes them, since whoever had the account could have
shared stories with it. **Revoke all my links** on **Your share links** stops
every working link you made at once: open it, tick the box to confirm, and
Tidings says how many links it revoked. It works even while the owner has
turned sharing by link off. Tidings does not delete old stories, so a
link does not end because a story ages; a story removed from the database
takes its links with it.

A story can have 10 working links at a time across the household, and each
member up to 100. Your links to a story are listed on its page, and **Your
share links** (linked from **Stories you sent**) shows up to 200 links.
Working links always have a **Revoke** button. Older working links keep
their place even when more recent links have expired or been revoked.

Links look like `https://reader.example/share/tdl_...`. The `tdl_` start tells
them apart from `tds_` reading tokens. Sharing by link needs `TIDINGS_BASE_URL`
set to the instance's public address. Visits are limited per client network,
with a separate, larger allowance for the pictures on a share page.

## For owners

Owners have an **Admin** link in the main navigation:

- **Invitations:** each link admits one person. Choose the expiry in days.
  The default is seven days. Leave it blank or enter zero for no expiry.
  An invitation always makes an account at once, without approval.
  Use **Show open invitations** to find links that still have uses left.
  **Older invitations** continues through the list in groups of 100.
- **Requests to join:** off by default, so Tidings stays invitation-only. Tick
  **Let people ask to join** in the members panel to let anybody ask at
  `/ask`; the sign-in page then links there. A request is a username, a
  password (12 characters or more) and a message to the owners of up to 500
  characters. It makes a pending account that can do nothing: signing in
  with it shows only "Your request is waiting for an owner to approve it",
  with buttons to sign out or withdraw the request. A pending account gets
  no session, reading token, share links, sent stories, household table,
  morning edition or SSH reader, and nobody can pick it under **Send to
  someone**. Owners see a count beside **Admin** and the queue in the
  members panel, with each username, message and request time, and choose
  **Approve** or **Decline**. Approval makes an ordinary member, never an
  owner; their entry in the panel then says who approved them and when,
  with their message. Declining deletes the account and frees the username.
  Requests nobody answers are deleted after 30 days. Tidings sends no
  email, so check the badge.

  | Setting | Who can make an account |
  | --- | --- |
  | Off (the default) | Only people with an invitation |
  | **Let people ask to join** on | Anybody can ask, an owner approves each one; invitations still skip approval |

  **Limits on requests** sets how many requests may wait at once (default
  50, 1 to 1000; beyond it the form says requests are paused) and how many
  one visitor's network may send an hour (default 5, 1 to 60). Changes
  apply at once. `tidings set-password` works on a pending account and
  leaves it pending.
- **Household members:** suspend, resume or remove a member. Pending
  requests are answered in the queue above the list instead. At least one active
  owner must remain. To reset a forgotten password, run
  `tidings set-password --username NAME` on the server. There is no email.
  A reset also revokes the member's working share links.
- **Household sources:** the shared sources behind the household table. Create
  household feed groups under **Feed groups**.
- **Suggested sources** lets owners choose which of the 42 catalog categories
  members can browse. New instances start with all categories
  enabled. Existing instances keep their settings and can use **Enable all
  categories** under **Admin**. Every subscription is a separate choice.
  The same feeds are available as full and category [OPML bundles](feeds/).
- **Feed images:** off by default. When on, Tidings fetches and caches pictures
  from feeds, so readers' browsers never contact publishers. When off, each
  picture in a story leaves a link with its description.
- **Web search:** set up SearXNG, Brave Search or Kagi without a restart, and see the result of the most recent provider
  request and check connectivity with a fixed test search.
- **Feed fetching:** **Fetch all feeds now** checks every source in the
  household immediately, including ones not yet due, failing ones, and ones
  the publisher called gone. It still waits for a publisher's `Retry-After`.
- **Site colors:** the palette everyone sees unless they pick their own.
- **Sharing by link:** on by default. Turn it off to stop members making links
  and to stop every existing link working until you turn it back on; links
  still expire on their own dates meanwhile. The section lists every member's
  working links, and you can revoke any of them.
- **Reading history:** on by default. Members see their own **Your reading**
  page; owners never see anyone's. Turning it off stops recording and deletes
  every member's history. It is stored in the database, so backups include it.
- **Instance metrics:** member, source and story totals, sources with errors,
  database size and backup status, plus site health: requests, errors and
  response times per kind of page, and counts of failed sign-ins. Metrics do not
  record who signs in or what anyone reads.

Some candidate feed URLs were found through [Plenary's public feed directory](https://github.com/plenaryapp/awesome-rss-feeds)
and [OPML News Feeds](https://github.com/ajdelaguila/opml-news-feeds).

## Hosting

| Setting | Default | Meaning |
| --- | --- | --- |
| `TIDINGS_ADDR` | `127.0.0.1:8085` | HTTP listener |
| `TIDINGS_DATA_DIR` | `./data` | Private data directory |
| `TIDINGS_BASE_URL` | unset | Public HTTPS address, used in invitation links |
| `TIDINGS_SECURE_COOKIES` | on with an HTTPS base URL | Set `true` to require HTTPS cookies |
| `TIDINGS_TRUSTED_PROXIES` | none | Proxy IPs or CIDRs whose forwarding headers to trust |
| `TIDINGS_HOME_HTTP` | `false` | `true` allows Tidings and Overlook over plain HTTP at private IP addresses, and a list such as `nas.local,100.64.0.0/10` at those too. Nothing is encrypted; leave it `false` unless you trust every device on your network |
| `TIDINGS_SEARXNG_URL` | unset | SearXNG search endpoint for finding feeds by interest |
| `TIDINGS_SEARXNG_ENGINES` | unset | Comma-separated SearXNG engine names to offer as individual choices |
| `TIDINGS_BRAVE_API_KEY` | unset | Brave Web Search API key for finding feeds by interest |
| `TIDINGS_KAGI_API_KEY` | unset | Kagi v1 Search API key for finding feeds by interest |
| `TIDINGS_BACKUP_INTERVAL` | `24h` | Automatic backup interval; `0` turns daily backups off, but not the one before an upgrade |
| `TIDINGS_BACKUP_KEEP` | `7` | Automatic backups to keep (1–30) |
| `TIDINGS_BACKUP_MAX_BYTES` | `10737418240` | Total size cap for automatic backups |
| `TIDINGS_BACKUP_COPY_MAX_BYTES` | `5368709120` | Size cap for one uncompressed snapshot |

Put Tidings behind an HTTPS reverse proxy. `tidings proxy-config caddy --domain
tidings.example.org` prints a starting configuration; `nginx` and `apache` also
work. Listening on anything other than loopback requires an HTTPS
`TIDINGS_BASE_URL`. The [hosting guide](docs/deployment.md) covers service
accounts, systemd and OpenRC, and logs. Optional app navigation and community
sign-in are in [Comfyware connections](docs/suite.md).

Configure one or more [web search services](docs/deployment.md#web-search)
to add web-assisted feed discovery. Tidings searches only the provider selected
by the reader, adds `RSS` to the query, and checks the returned sites for
working RSS, Atom or JSON feeds.

Things to know:

- Sessions last 30 days. Sign-in and join attempts are limited to 20 per 15
  minutes per client address.
- Tidings fetches only public HTTP(S) addresses on ports 80 and 443. Private
  networks and cloud metadata addresses are blocked, including after redirects.
  A feed fetch reads at most 4 MiB and 1,000 entries.
- `/healthz` answers without signing in and shows no data.
- Upgrades migrate the database on startup, after making a
  [verified backup](docs/automatic-backups.md#before-an-upgrade) of it. An older
  version cannot open a migrated database. Keep a copy on another machine too.

## Read over SSH

Enable the optional Wish terminal interface with an existing account and an
OpenSSH public key. See the [SSH setup guide](docs/ssh.md).

## Development

```sh
make check          # formatting, vet, race tests and mutation tests
make fuzz-smoke     # parser fuzzing
npm --prefix scripts/browser ci
npm --prefix scripts/browser exec -- playwright install chromium
make test-browser   # browser checks
```

Set `TIDINGS_SCREENSHOT_DIR` to save screenshots from the browser checks.
Checks against real publishers are opt-in:

```sh
TIDINGS_LIVE_FEEDS=1 go test ./internal/reader -run '^TestLiveCatalog$' -v -count=1 -timeout=300s
TIDINGS_LIVE_FETCH_TEST=1 go test ./internal/reader -run TestLiveCatalogFetch -v -parallel 4
```

Each release ships a starting set of directory profiles, which servers use
until their own checks catch up. After changing `internal/reader/catalog.json`,
refresh it so new sources start with a profile. This fetches every catalog
feed once through Tidings' public-only fetcher; a source that fails keeps its
previous profile:

```sh
make catalog-profiles
```

[Miniflux](https://miniflux.app/) inspired full-story extraction, link cleaning,
keyboard navigation and adaptive fetching. The town crier's
[generation prompt](docs/town-crier-prompt.txt) and [favicon notes](docs/favicon.md)
live in `docs/`.

## Support

You can [support Tidings on Ko-fi](https://ko-fi.com/airencracken). It helps
maintain Tidings and the other [Comfyware projects](https://comfyware.org/).


## License

Licensed under AGPL-3.0-or-later. Copyright 2026 Marcus J. Hildum.
See [LICENSE](LICENSE) and [third-party components](THIRD_PARTY.md).
