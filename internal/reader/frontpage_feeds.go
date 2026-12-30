// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// Every front page but Hacker News is read from its public feed. A feed
// shows only the present, so its history starts when a server does. To add
// one, add it here: it must be readable without an account, allow programs
// to read it, and link to the stories themselves.

const (
	// frontFeedEvery is how often a feed is read, and frontBusyEvery how
	// often one whose stories change through the day is.
	frontFeedEvery = 6 * time.Hour
	frontBusyEvery = time.Hour
	// tildesVotes is how many votes a Tildes story needs to count, which
	// about half reach. Its feed goes back days, so late ones still do.
	tildesVotes = 10
)

// frontFeed is a front page read from its feed.
type frontFeed struct {
	Source, Name, URL string
	// Sites are its own host names, whose pages are never stories.
	Sites []string
	// Few marks a feed short enough to read whole. A member who follows it
	// has all its stories already, so the shelf leaves it out for them.
	Few bool
	// Busy marks a feed read every hour.
	Busy bool
	// story finds an entry's id there, the story's address and its votes;
	// an empty id leaves the entry out.
	story func(Entry) (key, address string, points int)
}

var frontFeeds = []frontFeed{
	// Lobsters asks programs not to crawl its pages; the feed is allowed.
	{Source: frontLobsters, Name: "Lobsters", URL: "https://lobste.rs/rss", Sites: []string{"lobste.rs"}, Busy: true, story: lobstersStory},
	{Source: "tildes", Name: "Tildes", URL: "https://tildes.net/topics.rss", Sites: []string{"tildes.net", "tild.es"}, Busy: true, story: tildesStory},
	{Source: "bear", Name: "Bear Blog", URL: "https://bearblog.dev/discover/feed/", Sites: []string{"bearblog.dev"}, story: linkedStory},
	{Source: "pinboard", Name: "Pinboard", URL: "https://feeds.pinboard.in/rss/popular/", Sites: []string{"pinboard.in", "feeds.pinboard.in"}, story: linkedStory},
	{Source: "aldaily", Name: "Arts & Letters Daily", URL: "https://www.aldaily.com/feed/", Sites: []string{"aldaily.com"}, Few: true, story: linkedStory},
	{Source: "longreads", Name: "Longreads", URL: "https://longreads.com/feed/", Sites: []string{"longreads.com"}, Few: true, story: longreadsStory},
}

// every is how often the feed is read.
func (feed frontFeed) every() time.Duration {
	if feed.Busy {
		return frontBusyEvery
	}
	return frontFeedEvery
}

// frontPageSites are the front pages themselves.
var frontPageSites = func() map[string]bool {
	sites := map[string]bool{"news.ycombinator.com": true, "ycombinator.com": true, "hnrss.org": true}
	for _, feed := range frontFeeds {
		for _, site := range feed.Sites {
			sites[site] = true
		}
	}
	return sites
}()

// fewFrom is the source of a front page whose own feed a member can read
// whole, given that feed's site, or "".
func fewFrom(site string) string {
	for _, feed := range frontFeeds {
		if feed.Few && slices.Contains(feed.Sites, site) {
			return feed.Source
		}
	}
	return ""
}

// busyFrontPage says whether a site is a front page whose own feed carries
// so much that following it must not empty the shelf.
func busyFrontPage(site string) bool { return frontPageSites[site] && fewFrom(site) == "" }

// frontName is a front page as a reader knows it, or "" for an unknown one.
func frontName(source string) string {
	if source == frontHN {
		return "Hacker News"
	}
	for _, feed := range frontFeeds {
		if feed.Source == source {
			return feed.Name
		}
	}
	return ""
}

// frontNames lists every front page, joined for a sentence.
func frontNames(last string) string {
	names := []string{frontName(frontHN)}
	for _, feed := range frontFeeds {
		names = append(names, feed.Name)
	}
	return joinNames(names, last)
}

// frontHosts lists the hosts this server asks for front pages.
func frontHosts() string {
	hosts := []string{hostOf(hnSearch)}
	for _, feed := range frontFeeds {
		hosts = append(hosts, hostOf(feed.URL))
	}
	return joinNames(hosts, "and")
}

func hostOf(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func joinNames(names []string, last string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " " + last + " " + names[len(names)-1]
}

func lobstersStory(e Entry) (string, string, int) {
	key, _, _ := strings.Cut(linkAfter(e.BodyHTML, "https://lobste.rs/s/"), "/")
	return key, e.URL, 0
}

var tildesTally = regexp.MustCompile(`Votes: ([0-9]{1,6})\b`)

// tildesStory reads a topic whose comments are at ~group/id/words.
func tildesStory(e Entry) (string, string, int) {
	parts := strings.Split(linkAfter(e.BodyHTML, "https://tildes.net/~"), "/")
	tally := tildesTally.FindStringSubmatch(e.BodyHTML)
	if len(parts) < 2 || tally == nil {
		return "", "", 0
	}
	votes, err := strconv.Atoi(tally[1])
	if err != nil || votes < tildesVotes {
		return "", "", 0
	}
	return parts[1], e.URL, votes
}

// linkedStory reads a feed whose entries link straight to the stories.
func linkedStory(e Entry) (string, string, int) { return frontLinkKey(e.URL), e.URL, 0 }

// longreadsStory reads a post recommending one story, whose link carries a
// mark. Longreads' own essays have none, and its lists have several.
func longreadsStory(e Entry) (string, string, int) {
	original := ""
	for _, link := range links(e.BodyHTML) {
		u, err := url.Parse(link)
		if err != nil || u.Query().Get("src") != "longreads" {
			continue
		}
		q := u.Query()
		q.Del("src")
		u.RawQuery = q.Encode()
		if original != "" && original != u.String() {
			return "", "", 0
		}
		original = u.String()
	}
	return frontLinkKey(original), original, 0
}

// frontLinkKey names a story by its address, for front pages without ids.
func frontLinkKey(address string) string {
	if address == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(CleanArticleURL(address)))
	return hex.EncodeToString(sum[:10])
}

func links(body string) []string {
	var found []string
	z := html.NewTokenizer(strings.NewReader(body))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return found
		case html.StartTagToken:
			for _, attr := range z.Token().Attr {
				if attr.Key == "href" {
					found = append(found, attr.Val)
				}
			}
		}
	}
}

// linkAfter is what follows prefix in the first link that starts with it.
func linkAfter(body, prefix string) string {
	for _, link := range links(body) {
		if rest, ok := strings.CutPrefix(link, prefix); ok {
			return rest
		}
	}
	return ""
}

func (feed frontFeed) stories(entries []Entry, now time.Time) []frontStory {
	var stories []frontStory
	for _, e := range entries {
		key, address, points := feed.story(e)
		if story, ok := newFrontStory(feed.Source, key, e.Title, address, points, now); ok {
			stories = append(stories, story)
		}
	}
	return stories
}

// readNextFeed reads the first feed that is due, so a new server's first
// requests are spread over several minutes.
func (a *App) readNextFeed(ctx context.Context, now time.Time) error {
	for _, feed := range frontFeeds {
		state, err := a.Store.frontSource(ctx, feed.Source)
		if err != nil {
			return err
		}
		if state.waits(now) || state.Failures == 0 && now.Sub(time.Unix(state.Checked, 0)) < feed.every() {
			continue
		}
		return a.readFrontFeed(ctx, feed, state, now)
	}
	return nil
}

func (a *App) readFrontFeed(ctx context.Context, feed frontFeed, state frontSourceState, now time.Time) error {
	fetchCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	result, err := a.Fetcher.Fetch(fetchCtx, feed.URL, state.ETag, state.Modified)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.Join(fmt.Errorf("read %s: %w", feed.Name, err), a.Store.frontSourceFailed(ctx, feed.Source, now))
	}
	today := []string{now.UTC().Format(dayLayout)}
	if result.Unchanged {
		return a.Store.saveFrontStories(ctx, feed.Source, nil, today, state.ETag, state.Modified, now)
	}
	return a.Store.saveFrontStories(ctx, feed.Source, feed.stories(result.Feed.Entries, now), today, result.ETag, result.Modified, now)
}
