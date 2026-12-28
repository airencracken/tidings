// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"testing/quick"
	"time"
)

func trialSource(t *testing.T, s *Store, uid int64, name string, ends time.Time) Feed {
	t.Helper()
	f := Feed{URL: "https://" + name + ".example.org/feed", Title: name, TrialEnds: ends.Unix()}
	if err := s.Subscribe(t.Context(), uid, []Feed{f}, false); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow("SELECT id FROM feeds WHERE url=?", f.URL).Scan(&f.ID); err != nil {
		t.Fatal(err)
	}
	return f
}

// trialState describes one member's hold on a source in a word.
func trialState(t *testing.T, s *Store, uid, feed int64) string {
	t.Helper()
	var following, running, ended bool
	if err := s.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM subscriptions WHERE user_id=?1 AND feed_id=?2),
 EXISTS(SELECT 1 FROM source_trials WHERE user_id=?1 AND feed_id=?2 AND ended=0),
 EXISTS(SELECT 1 FROM source_trials WHERE user_id=?1 AND feed_id=?2 AND ended=1)`, uid, feed).Scan(&following, &running, &ended); err != nil {
		t.Fatal(err)
	}
	switch {
	case following && running && !ended:
		return "trial"
	case following && !running && !ended:
		return "following"
	case !following && !running && ended:
		return "ended"
	case !following && !running && !ended:
		return "none"
	}
	return fmt.Sprintf("broken: following %v, running %v, ended %v", following, running, ended)
}

func TestTrialEndsByItselfAndCanBeFollowedAgain(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	now := time.Now()
	f := trialSource(t, h.store, 2, "tried", now.Add(trialLength))
	other := trialSource(t, h.store, 3, "tried", now.Add(2*trialLength))
	applyRepeatStories(t, h.store, f, repeatStory("one", "A story worth keeping", now.Unix()), repeatStory("two", "Another story", now.Unix()))
	tasteExec(t, h.store, "INSERT INTO states(user_id,entry_id,saved) VALUES(2,?,1)", repeatID(t, h.store, f, "one"))

	if n, err := h.store.EndTrials(t.Context(), now.Add(trialLength-time.Second)); err != nil || n != 0 || trialState(t, h.store, 2, f.ID) != "trial" {
		t.Fatal("the trial ended early", n, err)
	}
	if n, err := h.store.EndTrials(t.Context(), now.Add(trialLength)); err != nil || n != 1 {
		t.Fatal("the trial did not end once", n, err)
	}
	if got := trialState(t, h.store, 2, f.ID); got != "ended" {
		t.Fatal(got)
	}
	if got := trialState(t, h.store, 3, other.ID); got != "trial" {
		t.Fatal("another member's trial changed:", got)
	}
	if saved := entries(t, h.store, 2, "saved"); len(saved) != 1 {
		t.Fatal("the saved story was lost", len(saved))
	}
	body := h.request(2, "GET", "/sources", nil).Body.String()
	if !strings.Contains(body, "Trials that ended") || !strings.Contains(body, fmt.Sprintf(`action="/source/%d/follow"`, f.ID)) {
		t.Fatal("the Sources page does not say the trial ended")
	}
	if strings.Contains(h.request(1, "GET", "/sources", nil).Body.String(), "Trials that ended") {
		t.Fatal("another member sees the ended trial")
	}
	if w := h.request(1, "POST", fmt.Sprintf("/source/%d/follow", f.ID), nil); w.Code != 404 {
		t.Fatal("a member followed a source only someone else tried", w.Code)
	}
	if w := h.request(2, "POST", fmt.Sprintf("/source/%d/follow", f.ID), nil); w.Code != 303 || !strings.Contains(w.Header().Get("Location"), "notice=subscribed") {
		t.Fatal(w.Code, w.Header())
	}
	h.app.Wait()
	if got := trialState(t, h.store, 2, f.ID); got != "following" {
		t.Fatal("following again gave", got)
	}
	if n, err := h.store.EndTrials(t.Context(), now.Add(100*trialLength)); err != nil || n != 1 || trialState(t, h.store, 2, f.ID) != "following" {
		t.Fatal("a source followed for good was ended", n, err)
	}
}

func TestEndedTrialsAreForgotten(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	now := time.Now()
	f := trialSource(t, s, 2, "brief", now)
	for _, step := range []struct {
		at   time.Time
		want string
	}{{now, "ended"}, {now.Add(trialRemembered - time.Second), "ended"}, {now.Add(trialRemembered), "none"}} {
		if _, err := s.EndTrials(t.Context(), step.at); err != nil {
			t.Fatal(err)
		}
		if got := trialState(t, s, 2, f.ID); got != step.want {
			t.Fatalf("at %v: %s, want %s", step.at.Sub(now), got, step.want)
		}
	}
}

func TestKeepingATrial(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	f := trialSource(t, h.store, 2, "kept", time.Now().Add(trialLength))
	path := fmt.Sprintf("/source/%d", f.ID)
	if body := h.request(2, "GET", path, nil).Body.String(); !strings.Contains(body, "On trial until") || !strings.Contains(body, "Keep source") {
		t.Fatal("the source page does not offer to keep the trial")
	}
	if body := h.request(2, "GET", "/sources", nil).Body.String(); !strings.Contains(body, "On trial until") {
		t.Fatal("the Sources page does not mark the trial")
	}
	if w := h.request(2, "POST", path+"/follow", url.Values{"csrf": {"forged"}}); w.Code != 403 || trialState(t, h.store, 2, f.ID) != "trial" {
		t.Fatal("kept without a valid form", w.Code)
	}
	if w := h.request(2, "POST", path+"/follow", nil); w.Code != 303 || !strings.Contains(w.Header().Get("Location"), "notice=kept") {
		t.Fatal(w.Code, w.Header())
	}
	if got := trialState(t, h.store, 2, f.ID); got != "following" {
		t.Fatal(got)
	}
	if strings.Contains(h.request(2, "GET", path, nil).Body.String(), "On trial") {
		t.Fatal("a kept source still says it is on trial")
	}
	// Following it any other way keeps it too.
	g := trialSource(t, h.store, 2, "imported", time.Now().Add(trialLength))
	if err := h.store.Subscribe(t.Context(), 2, []Feed{{URL: g.URL}}, false); err != nil || trialState(t, h.store, 2, g.ID) != "following" {
		t.Fatal("following a source on trial did not keep it", err)
	}
}

func TestTrialNeverReplacesASubscription(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	f := testSource(t, s, 2, "longstanding", false)
	if err := s.Subscribe(t.Context(), 2, []Feed{{URL: f.URL, TrialEnds: 1}}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EndTrials(t.Context(), time.Now()); err != nil || trialState(t, s, 2, f.ID) != "following" {
		t.Fatal("trying a followed source put it on trial", err)
	}
	// Trying a source twice keeps the first end date.
	g := trialSource(t, s, 2, "twice", time.Unix(5000, 0))
	trialSource(t, s, 2, "twice", time.Unix(9000, 0))
	feeds, err := s.Feeds(t.Context(), 2, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range feeds {
		if got.ID == g.ID && got.TrialEnds != 5000 || got.ID == f.ID && got.TrialEnds != 0 {
			t.Fatalf("%s ends %d", got.Title, got.TrialEnds)
		}
	}
	// Unfollowing leaves nothing behind.
	if err := s.Unsubscribe(t.Context(), 2, g.ID, false); err != nil || trialState(t, s, 2, g.ID) != "none" {
		t.Fatal("an unfollowed trial left a record", err)
	}
}

// However a member tries, follows, keeps, unfollows and waits, a running
// trial always has a subscription and an ended one never does.
func TestTrialStatesStayConsistent(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	const address = "https://property.example.org/feed"
	if err := s.Subscribe(t.Context(), 1, []Feed{{URL: address}}, false); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := s.DB.QueryRow("SELECT id FROM feeds WHERE url=?", address).Scan(&id); err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	check := func(steps []uint8) bool {
		for _, step := range steps {
			before := trialState(t, s, 2, id)
			var err error
			want := before
			switch step % 5 {
			case 0:
				err = s.Subscribe(t.Context(), 2, []Feed{{URL: address, TrialEnds: clock.Add(trialLength).Unix()}}, false)
				if before == "none" || before == "ended" {
					want = "trial"
				}
			case 1:
				err = s.Subscribe(t.Context(), 2, []Feed{{URL: address}}, false)
				want = "following"
			case 2:
				err = s.Unsubscribe(t.Context(), 2, id, false)
				if before != "ended" {
					want = "none"
				}
			case 3:
				clock = clock.Add(trialLength)
				_, err = s.EndTrials(t.Context(), clock)
				switch before {
				case "trial":
					want = "ended"
				case "ended":
					want = "none"
				}
			case 4:
				_, err = s.EndTrials(t.Context(), clock)
			}
			if got := trialState(t, s, 2, id); err != nil || got != want {
				t.Logf("step %d from %s: %s, want %s (%v)", step%5, before, got, want, err)
				return false
			}
		}
		return trialState(t, s, 1, id) == "following"
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 40}); err != nil {
		t.Fatal(err)
	}
}

func TestEndingTrialsIsAtomic(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	now := time.Now()
	a, b := trialSource(t, s, 2, "first", now), trialSource(t, s, 2, "second", now)
	tasteExec(t, s, fmt.Sprintf("CREATE TRIGGER fail_end BEFORE DELETE ON subscriptions WHEN OLD.feed_id=%d BEGIN SELECT RAISE(ABORT,'injected'); END", b.ID))
	if _, err := s.EndTrials(t.Context(), now); err == nil {
		t.Fatal("the failure was hidden")
	}
	for _, f := range []Feed{a, b} {
		if got := trialState(t, s, 2, f.ID); got != "trial" {
			t.Fatalf("%s was left %s", f.Title, got)
		}
	}
	tasteExec(t, s, "DROP TRIGGER fail_end")
	// Starting a batch of trials is all or nothing too.
	tasteExec(t, s, "CREATE TRIGGER fail_start BEFORE INSERT ON source_trials WHEN NEW.ends=7 BEGIN SELECT RAISE(ABORT,'injected'); END")
	err := s.Subscribe(t.Context(), 3, []Feed{{URL: "https://ok.example.org/feed", TrialEnds: 6}, {URL: "https://bad.example.org/feed", TrialEnds: 7}}, false)
	if feeds, listErr := s.Feeds(t.Context(), 3, false); err == nil || listErr != nil || len(feeds) != 0 {
		t.Fatal("half a batch was followed", err, listErr, len(feeds))
	}
}

func TestTrialFollowsAMovedSource(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ old, target, want string }{
		{"trial", "none", "trial"},
		{"trial", "ended", "trial"},
		{"trial", "following", "following"},
		{"following", "trial", "following"},
		{"following", "none", "following"},
		{"trial", "trial", "trial"},
	} {
		t.Run(c.old+" to "+c.target, func(t *testing.T) {
			t.Parallel()
			s := testStore(t)
			start := func(name, state string) Feed {
				f := trialSource(t, s, 2, name, time.Now().Add(trialLength))
				// Someone else reads both, so the move changes rows.
				if err := s.Subscribe(t.Context(), 3, []Feed{{URL: f.URL}}, false); err != nil {
					t.Fatal(err)
				}
				var err error
				switch state {
				case "following":
					err = s.Subscribe(t.Context(), 2, []Feed{{URL: f.URL}}, false)
				case "none":
					err = s.Unsubscribe(t.Context(), 2, f.ID, false)
				case "ended":
					tasteExec(t, s, "UPDATE source_trials SET ends=1 WHERE user_id=2 AND feed_id=?", f.ID)
					_, err = s.EndTrials(t.Context(), time.Unix(2, 0))
				}
				if got := trialState(t, s, 2, f.ID); err != nil || got != state {
					t.Fatal("setting up", state, got, err)
				}
				return f
			}
			target := start("newhome", c.target)
			old := start("oldhome", c.old)
			tasteExec(t, s, "UPDATE feeds SET moved_to=?,moved_count=? WHERE id=?", target.URL, movedChecks, old.ID)
			if err := s.moveSource(t.Context(), User{ID: 2}, old.ID, false); err != nil {
				t.Fatal(err)
			}
			if got := trialState(t, s, 2, target.ID); got != c.want {
				t.Errorf("the new address is %s, want %s", got, c.want)
			}
			if got := trialState(t, s, 2, old.ID); got != "none" {
				t.Errorf("the old address is %s", got)
			}
			if got := trialState(t, s, 3, target.ID); got != "following" {
				t.Errorf("another member is %s", got)
			}
		})
	}
}

func TestTrialSurvivesExportAndRestore(t *testing.T) {
	t.Parallel()
	source, destination := testStore(t), testStore(t)
	ends := time.Now().Add(trialLength / 2)
	trialSource(t, source, 2, "carried", ends)
	testSource(t, source, 2, "settled", false)
	data, err := source.Export(t.Context(), User{ID: 2, Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(data)
	if err != nil || strings.Count(string(raw), `"trial_ends"`) != 1 {
		t.Fatal("the export does not mark exactly the trial", err)
	}
	restore := func(uid int64, ends int64) (Feed, error) {
		for i := range data.Feeds {
			if data.Feeds[i].Title == "carried" {
				data.Feeds[i].TrialEnds = ends
			}
		}
		if err := destination.RestorePersonal(t.Context(), User{ID: uid}, data); err != nil {
			return Feed{}, err
		}
		feeds, err := destination.Feeds(t.Context(), uid, false)
		for _, f := range feeds {
			if strings.Contains(f.URL, "carried") {
				return f, err
			}
		}
		return Feed{}, fmt.Errorf("not restored: %v", err)
	}
	if f, err := restore(3, ends.Unix()); err != nil || f.TrialEnds != ends.Unix() {
		t.Fatal("the trial changed", f.TrialEnds, err)
	}
	// An edited file cannot hold a source on trial for longer than a trial.
	if f, err := restore(2, ends.Add(1000*trialLength).Unix()); err != nil || f.TrialEnds > time.Now().Add(trialLength).Unix() {
		t.Fatal("an overlong trial was accepted", f.TrialEnds, err)
	}
	// An existing choice wins, and a nonsense date is refused.
	if err := destination.Subscribe(t.Context(), 1, []Feed{{URL: "https://carried.example.org/feed"}}, false); err != nil {
		t.Fatal(err)
	}
	if f, err := restore(1, ends.Unix()); err != nil || f.TrialEnds != 0 {
		t.Fatal("a restore put a followed source on trial", err)
	}
	if _, err := restore(1, -1); err == nil {
		t.Fatal("a negative trial end was accepted")
	}
}

func TestTrialSchema(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	f := testSource(t, s, 2, "schema", false)
	for _, values := range []string{"2,%d,0,0", "2,%d,-5,0", "2,%d,10,2", "99,%d,10,0", "2,%d+900,10,0", "2,%d,NULL,0"} {
		if _, err := s.DB.Exec("INSERT INTO source_trials(user_id,feed_id,ends,ended) VALUES(" + fmt.Sprintf(values, f.ID) + ")"); err == nil {
			t.Errorf("accepted %s", values)
		}
	}
	// Schema 29 databases gain the table and both triggers, and keep every
	// subscription as an ordinary one.
	tasteExec(t, s, "DROP TRIGGER source_trial_unfollowed; DROP TRIGGER source_trial_followed_again; DROP TABLE source_trials; PRAGMA user_version=29")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(s.Directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	var objects int
	if err := upgraded.DB.QueryRow("SELECT count(*) FROM sqlite_master WHERE name LIKE 'source_trial%'").Scan(&objects); err != nil || objects != 4 {
		t.Fatal("the upgrade made", objects, "of 4 objects", err)
	}
	if got := trialState(t, upgraded, 2, f.ID); got != "following" {
		t.Fatal("after the upgrade the source is", got)
	}
	trialSource(t, upgraded, 2, "after", time.Now().Add(trialLength))
}

// Background checks end trials without anyone opening a page.
func TestPollEndsTrials(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	f := trialSource(t, h.store, 2, "polled", time.Now().Add(-time.Minute))
	h.app.endTrials(t.Context(), time.Now())
	if got := trialState(t, h.store, 2, f.ID); got != "ended" {
		t.Fatal(got)
	}
	again := trialSource(t, h.store, 2, "again", time.Now().Add(-time.Minute))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); h.app.Poll(ctx, time.Hour) }()
	// As the server does, stop polling before waiting for the work it started.
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(10 * time.Second)
	for trialState(t, h.store, 2, again.ID) != "ended" {
		if time.Now().After(deadline) {
			t.Fatal("starting the server did not end the trial")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTryingSourcesFromDiscover(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	first, second := h.app.Catalog[0], h.app.Catalog[1]
	for _, form := range []url.Values{
		{"pick": {first.URL}, "trial": {"2"}}, {"pick": {first.URL}, "trial": {"1", "1"}}, {"pick": {first.URL}, "trial": {""}},
		{"only": {first.URL}, "trial": {"1"}}, {"trial": {"1"}}, {"pick": {first.URL}, "trial": {"1"}, "scope": {"household"}},
	} {
		if w := h.request(2, "POST", "/discover/follow", form); w.Code != 400 {
			t.Errorf("%v: %d", form, w.Code)
		}
	}
	if feeds, err := h.store.Feeds(t.Context(), 2, false); err != nil || len(feeds) != 0 {
		t.Fatal("a refused form followed something", err)
	}
	w := h.request(2, "POST", "/discover/follow", url.Values{"pick": {first.URL, second.URL}, "trial": {"1"}})
	if w.Code != 303 || !strings.Contains(w.Header().Get("Location"), "notice=trial-started") {
		t.Fatal(w.Code, w.Header())
	}
	h.app.Wait()
	feeds, err := h.store.Feeds(t.Context(), 2, false)
	if err != nil || len(feeds) != 2 {
		t.Fatal(len(feeds), err)
	}
	for _, f := range feeds {
		if left := time.Until(time.Unix(f.TrialEnds, 0)); left < trialLength-time.Minute || left > trialLength {
			t.Errorf("%s ends in %v", f.Title, left)
		}
	}
}

func TestReadingViewRemindsBeforeATrialEnds(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	now := time.Now()
	soon := trialSource(t, h.store, 2, "endingsoon", now.Add(trialReminder-time.Hour))
	other := trialSource(t, h.store, 2, "alsosoon", now.Add(time.Hour))
	trialSource(t, h.store, 2, "farfromdone", now.Add(trialReminder+time.Hour))
	trialSource(t, h.store, 3, "theirtrial", now.Add(time.Hour))
	testSource(t, h.store, 2, "settled", false)
	reminder := func(uid int64, path string) string {
		w := h.request(uid, "GET", path, nil)
		if w.Code != 200 {
			t.Fatal(path, w.Code)
		}
		_, after, found := strings.Cut(w.Body.String(), `id="trials-ending-title"`)
		if !found {
			return ""
		}
		text, _, _ := strings.Cut(after, "</ul>")
		return text
	}
	for _, path := range []string{"/", "/?view=all", "/?view=saved"} {
		got := reminder(2, path)
		if !strings.Contains(got, "endingsoon") || strings.Index(got, "alsosoon") > strings.Index(got, "endingsoon") || !strings.Contains(got, "alsosoon") {
			t.Errorf("%s does not remind, soonest first: %q", path, got)
		}
		if strings.Contains(got, "farfromdone") || strings.Contains(got, "theirtrial") || strings.Contains(got, "settled") {
			t.Errorf("%s reminds about the wrong source", path)
		}
	}
	if reminder(1, "/") != "" || reminder(2, "/?view=search") != "" {
		t.Error("a reminder where there should be none")
	}
	form := func(to string) url.Values { return url.Values{"from": {"reading"}, "return_to": {to}} }
	w := h.request(2, "POST", fmt.Sprintf("/source/%d/follow", soon.ID), form("/?view=all&notice=read"))
	if got := w.Header().Get("Location"); w.Code != 303 || got != "/?notice=kept&view=all" || trialState(t, h.store, 2, soon.ID) != "following" {
		t.Error("keeping from the reading view", w.Code, got)
	}
	w = h.request(2, "POST", fmt.Sprintf("/sources/%d/remove", other.ID), form("/sources"))
	if got := w.Header().Get("Location"); w.Code != 303 || got != "/?notice=removed" || trialState(t, h.store, 2, other.ID) != "none" {
		t.Error("unfollowing from the reading view", w.Code, got)
	}
	if got := reminder(2, "/"); got != "" {
		t.Errorf("answered reminders stayed: %q", got)
	}
}
