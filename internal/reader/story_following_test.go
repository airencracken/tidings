// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestStoryFollowingTracksVisibleCoverageAcrossPublishers(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	ctx := t.Context()
	now := time.Now()
	start := testSource(t, h.store, 2, "first-publisher", false)
	second := testSource(t, h.store, 2, "second-publisher", false)
	third := testSource(t, h.store, 2, "third-publisher", false)
	hiddenFeed := testSource(t, h.store, 3, "unavailable-publisher", false)
	base := followSample("seed", "Typhoon Pilar damages Cebu bridge and closes highway", "Typhoon Pilar damaged the Cebu bridge. Repairs will close the highway for one week.", now.Add(-5*24*time.Hour))
	seed := applyFollowFixture(t, h.store, start, base)
	itemPath := fmt.Sprintf("/story/%d", seed)
	if got := h.request(2, "GET", itemPath, nil); got.Code != 200 || !strings.Contains(got.Body.String(), "Follow updates") {
		t.Fatal("article lacks a follow action", got.Code, got.Body)
	}
	if got := h.request(3, "POST", itemPath+"/follow", nil); got.Code != 404 {
		t.Fatal("the seed article was visible to another user", got.Code)
	}
	if got := h.request(2, "POST", itemPath+"/follow", url.Values{"csrf": {"forged"}}); got.Code != 403 {
		t.Fatal("follow accepted a forged form", got.Code)
	}
	created := h.request(2, "POST", itemPath+"/follow", nil)
	path := created.Header().Get("Location")
	if created.Code != 303 || !strings.HasPrefix(path, "/following/") {
		t.Fatal("could not follow the story", created.Code, created.Body)
	}
	if got := h.request(2, "POST", itemPath+"/follow", nil); got.Header().Get("Location") != path {
		t.Fatal("following again created a duplicate", got.Code, got.Header())
	}
	next := followSample("update", "Cebu bridge reopens to traffic following Typhoon Pilar", "Typhoon Pilar damaged the Cebu bridge last week. County crews have reopened it.", now)
	update := applyFollowFixture(t, h.store, second, next)
	copy := next
	copy.Key, copy.URL = "other-version", "https://third.example.org/update"
	applyFollowFixture(t, h.store, third, copy)
	unrelated := followSample("new", "Local team wins title in Cebu after late comeback", "The Cebu team has a new championship.", now)
	applyFollowFixture(t, h.store, second, unrelated)
	mustNotSee := next
	mustNotSee.Key, mustNotSee.Title = "secret", "Cebu bridge reopened following Typhoon Pilar amid secret complaint"
	applyFollowFixture(t, h.store, hiddenFeed, mustNotSee)

	index := h.request(2, "GET", "/following", nil)
	if index.Code != 200 || !strings.Contains(index.Body.String(), "1 new article") {
		t.Fatal("did not count a cross-publisher update once", index.Code, index.Body)
	}
	if home := h.request(2, "GET", "/", nil); !strings.Contains(home.Body.String(), "Following <small>(1 new)</small>") {
		t.Fatal("the reading table did not show a link to new follow-ups")
	}
	body := h.request(2, "GET", path, nil)
	if body.Code != 200 || !strings.Contains(body.Body.String(), "third-publisher") ||
		!strings.Contains(body.Body.String(), "second-publisher") || !strings.Contains(body.Body.String(), "New follow-up") ||
		strings.Contains(body.Body.String(), "championship") || strings.Contains(body.Body.String(), "secret complaint") {
		t.Fatal("timeline missed the update or exposed unrelated coverage", body.Code, body.Body)
	}
	if got := h.request(3, "GET", path, nil); got.Code != 404 {
		t.Fatal("another reader saw the timeline", got.Code)
	}
	if got := h.request(3, "POST", path+"/remove", nil); got.Code != 404 {
		t.Fatal("another reader removed the timeline", got.Code)
	}
	updatePath := fmt.Sprintf("/story/%d", update)
	article := h.request(2, "GET", updatePath+"?"+url.Values{"return_to": {path}}.Encode(), nil)
	if article.Code != 200 || !strings.Contains(article.Body.String(), "Back to followed story") ||
		!strings.Contains(article.Body.String(), "View followed story") {
		t.Fatal("article did not link back to its timeline", article.Code)
	}
	if err := h.store.SetState(ctx, 2, update, "read", true); err != nil {
		t.Fatal(err)
	}
	if got := h.request(2, "GET", "/following", nil); !strings.Contains(got.Body.String(), "No new articles") {
		t.Fatal("reading state did not clear the new count")
	}
	if err := h.store.Unsubscribe(ctx, 2, second.ID, false); err != nil {
		t.Fatal(err)
	}
	if got := h.request(2, "GET", path, nil); strings.Contains(got.Body.String(), "second-publisher") {
		t.Fatal("timeline preserved access to an unfollowed source")
	}
	if err := h.store.Unsubscribe(ctx, 2, start.ID, false); err != nil {
		t.Fatal(err)
	}
	if got := h.request(2, "GET", path, nil); got.Code != 404 {
		t.Fatal("timeline preserved access to an unavailable seed", got.Code)
	}
	index = h.request(2, "GET", "/following", nil)
	if !strings.Contains(index.Body.String(), "Story unavailable") || strings.Contains(index.Body.String(), base.Title) {
		t.Fatal("index revealed an unavailable seed", index.Body)
	}
	if got := h.request(2, "POST", path+"/remove", nil); got.Code != 303 {
		t.Fatal("reader could not remove an unavailable followed story", got.Code)
	}
}

func TestFollowedStoryEndsAndCanBeRenewed(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	ctx := t.Context()
	now := time.Now()
	feed := testSource(t, h.store, 2, "original", false)
	other := testSource(t, h.store, 2, "updates", false)
	base := followSample("seed", "Typhoon Pilar damages Cebu bridge and closes highway", "Typhoon Pilar damaged the Cebu bridge.", now.Add(-17*24*time.Hour))
	seed := applyFollowFixture(t, h.store, feed, base)
	follow, err := h.store.followStory(ctx, 2, seed, now.Add(-15*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	missed := followSample("missed", "Cebu bridge closes again following Typhoon Pilar", "Typhoon Pilar left the Cebu bridge in need of repairs.", now.Add(-time.Hour))
	applyFollowFixture(t, h.store, other, missed)
	path := followingPath(follow)
	if got := h.request(2, "GET", path, nil); got.Code != 200 || !strings.Contains(got.Body.String(), "Follow for another two weeks") ||
		strings.Contains(got.Body.String(), missed.Title) {
		t.Fatal("expired follow picked up more coverage or could not be renewed", got.Code)
	}
	if got := h.request(2, "POST", path+"/renew", nil); got.Code != 303 {
		t.Fatal("follow could not be renewed", got.Code, got.Body)
	}
	news := followSample("resumed", "Typhoon Pilar repairs advance on Cebu bridge", "The Cebu bridge needs more work after Typhoon Pilar.", now)
	id := applyFollowFixture(t, h.store, other, news)
	if got := h.request(2, "GET", path, nil); !strings.Contains(got.Body.String(), news.Title) || strings.Contains(got.Body.String(), missed.Title) {
		t.Fatal("renewal failed or backfilled expired stories", got.Code, got.Body)
	}
	form := url.Values{"entry": {strconv.FormatInt(id, 10)}}
	if got := h.request(3, "POST", path+"/hide", form); got.Code != 404 {
		t.Fatal("another reader hid this follow-up", got.Code)
	}
	form.Del("csrf")
	if got := h.request(2, "POST", path+"/hide", form); got.Code != 303 {
		t.Fatal("could not hide a false match", got.Code)
	}
	if got := h.request(2, "GET", path, nil); strings.Contains(got.Body.String(), news.Title) {
		t.Fatal("hidden article stayed in timeline")
	}
	if got, err := h.store.Entry(ctx, 2, id); err != nil || got.Skipped {
		t.Fatal("hiding a match altered global reading state", got, err)
	}
}

func followSample(key, title, body string, when time.Time) Entry {
	return Entry{Key: key, Title: title, Body: body, Published: when.Unix(), URL: "https://stories.example.org/" + key}
}

func applyFollowFixture(t *testing.T, s *Store, feed Feed, entry Entry) int64 {
	t.Helper()
	if err := s.ApplyFetch(t.Context(), feed, FetchResult{Feed: ParsedFeed{Title: feed.Title, Entries: []Entry{entry}}}); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := s.DB.QueryRow("SELECT id FROM entries WHERE key=? AND feed_id=?", entry.Key, feed.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestStoryFollowingIsAtomicAndHonorsSourceMutes(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	ctx := t.Context()
	now := time.Now()
	original := testSource(t, s, 2, "original", false)
	outlet := testSource(t, s, 2, "other-news", false)
	start := followSample("base", "Typhoon Pilar damages Cebu bridge and closes highway", "Typhoon Pilar damaged the Cebu bridge.", now.Add(-5*24*time.Hour))
	seed := applyFollowFixture(t, s, original, start)
	follow, err := s.followStory(ctx, 2, seed, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`CREATE TRIGGER stop_follow_insert BEFORE INSERT ON followed_story_articles
 BEGIN SELECT RAISE(ABORT,'test transaction'); END`); err != nil {
		t.Fatal(err)
	}
	fresh := followSample("updates", "Cebu bridge repairs follow damage from Typhoon Pilar", "Typhoon Pilar damaged the Cebu bridge. Repairs are under way.", now)
	result := FetchResult{Feed: ParsedFeed{Title: outlet.Title, Entries: []Entry{fresh}}}
	if err := s.ApplyFetch(ctx, outlet, result); err == nil {
		t.Fatal("failed follow-up insertion reported a successful fetch")
	}
	var count int
	if err := s.DB.QueryRow("SELECT count(*) FROM entries WHERE key='updates'").Scan(&count); err != nil || count != 0 {
		t.Fatal("feed refresh was partially committed", count, err)
	}
	if _, err := s.DB.Exec("DROP TRIGGER stop_follow_insert"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO source_mutes(user_id,feed_id,phrases) VALUES(2,?,'["repairs"]')`, outlet.ID); err != nil {
		t.Fatal(err)
	}
	applyFollowFixture(t, s, outlet, fresh)
	articles, err := s.followedArticles(ctx, 2, follow)
	if err != nil || len(articles) != 1 || articles[0].ID != seed {
		t.Fatal("muted source phrase surfaced a follow-up", articles, err)
	}
}
