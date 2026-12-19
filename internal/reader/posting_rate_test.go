package reader

import (
	"fmt"
	"testing"
	"time"
)

func TestPostingDelayFollowsPostingRate(t *testing.T) {
	t.Parallel()
	for _, n := range []int{-3, 0} {
		if d, ok := postingDelay(n); ok || d != 0 {
			t.Fatalf("a source with %d recent stories counted as active: %v %v", n, d, ok)
		}
	}
	if d, _ := postingDelay(1); d != activePoll {
		t.Fatalf("one story in two weeks should wait the longest active delay, got %v", d)
	}
	if d, _ := postingDelay(1 << 30); d != busyPoll {
		t.Fatalf("a flood of stories should wait the shortest delay, got %v", d)
	}
	// Ten stories a day: one every 2.4 hours, checked four times as often.
	if d, _ := postingDelay(140); d != 36*time.Minute {
		t.Fatalf("ten stories a day: got %v", d)
	}
	previous := activePoll
	for n := 1; n <= 20000; n++ {
		d, ok := postingDelay(n)
		if !ok || d < busyPoll || d > activePoll || d > previous {
			t.Fatalf("delay for %d stories out of bounds or growing: %v (previous %v)", n, d, previous)
		}
		previous = d
	}
}

// A source that posted recently is checked by its posting rate even after a
// run of empty checks, which used to double the wait toward a day.
func TestActiveSourcesStayCheckedThroughQuietSpells(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	f := testSource(t, s, 2, "steady", false)
	now := time.Now()
	var entries []Entry
	for i := range 14 {
		entries = append(entries, Entry{Key: fmt.Sprintf("recent-%d", i), Title: fmt.Sprintf("Recent %d", i), URL: fmt.Sprintf("https://example.org/steady/%d", i), Published: now.Add(-time.Duration(i) * 24 * time.Hour).Unix()})
	}
	if err := s.ApplyFetch(t.Context(), f, FetchResult{Feed: ParsedFeed{Title: "steady", Entries: entries}}); err != nil {
		t.Fatal(err)
	}
	want, _ := postingDelay(14)
	for range 6 {
		if _, err := s.DB.Exec("UPDATE feeds SET checked=? WHERE id=?", time.Now().Add(-time.Hour).Unix(), f.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.ApplyFetch(t.Context(), f, FetchResult{Unchanged: true}); err != nil {
			t.Fatal(err)
		}
		var interval, next int64
		if err := s.DB.QueryRow("SELECT poll_interval,next_check FROM feeds WHERE id=?", f.ID).Scan(&interval, &next); err != nil {
			t.Fatal(err)
		}
		if time.Duration(interval)*time.Second != want || next > time.Now().Add(want*11/10+time.Second).Unix() {
			t.Fatalf("empty check stretched an active source: interval %ds, next in %v, want %v", interval, time.Until(time.Unix(next, 0)), want)
		}
	}

	// Stories older than the window, private imports and stories dated far
	// ahead do not count: the source is quiet and backs off as before.
	if _, err := s.DB.Exec("UPDATE entries SET published=? WHERE feed_id=?", now.Add(-30*24*time.Hour).Unix(), f.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO entries(feed_id,key,title,url,body,published,import_owner,original_key) VALUES(?,?,?,?,?,?,2,'orig'),(?,?,?,?,?,?,NULL,'')`,
		f.ID, "imported", "Imported", "https://example.org/steady/imported", "", now.Unix(),
		f.ID, "future", "Future", "https://example.org/steady/future", "", now.Add(48*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("UPDATE feeds SET checked=?,poll_interval=1800 WHERE id=?", now.Add(-time.Hour).Unix(), f.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyFetch(t.Context(), f, FetchResult{Unchanged: true}); err != nil {
		t.Fatal(err)
	}
	var interval int64
	if err := s.DB.QueryRow("SELECT poll_interval FROM feeds WHERE id=?", f.ID).Scan(&interval); err != nil || interval != 3600 {
		t.Fatalf("a quiet source should double its wait, got %ds: %v", interval, err)
	}
}
