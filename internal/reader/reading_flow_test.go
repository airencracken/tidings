// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Shelves have no control that marks every story on the page read: one
// click there could hide a page of stories nobody looked at.
func TestShelvesOfferNoMarkPageRead(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	testSource(t, h.store, 2, "first", false)
	testSource(t, h.store, 2, "second", false)
	for _, path := range []string{"/", "/?view=all", "/?view=saved", "/?view=skipped", "/?view=interests"} {
		w := h.request(2, "GET", path, nil)
		body := w.Body.String()
		if w.Code != http.StatusOK || strings.Contains(body, "Mark this page read") {
			t.Fatalf("%s offers to mark the whole page read, status %d", path, w.Code)
		}
		if strings.Contains(body, `action="/read-page"`) {
			t.Fatalf("%s posts to /read-page without a story group", path)
		}
	}
	if w := h.request(2, "GET", "/", nil); !strings.Contains(w.Body.String(), "story-row") {
		t.Fatal("the unread shelf lost its stories")
	}
}

// Marking a story read at its end is each reader's own choice, on by
// default, and the story page offers it only while the story is unread.
func TestAutoReadPreference(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	f := testSource(t, h.store, 2, "finished", false)
	story := fmt.Sprintf("/story/%d", entryID(t, h.store, f))
	const path = "/account/auto-read"
	const marker = `data-auto-read="8"`
	check := func(uid int64, want bool) {
		t.Helper()
		account := h.request(uid, "GET", "/account", nil).Body.String()
		i := strings.Index(account, `action="/account/auto-read"`)
		if i < 0 {
			t.Fatalf("reader %d has no finished-story preference", uid)
		}
		form := account[i : i+strings.Index(account[i:], "</form>")]
		if strings.Contains(form, "checked") != want {
			t.Fatalf("reader %d: preference shown as %v, want %v", uid, !want, want)
		}
		if uid == 2 {
			page := h.request(uid, "GET", story, nil).Body.String()
			if strings.Contains(page, marker) != want {
				t.Fatalf("story page offered auto-read %v, want %v", !want, want)
			}
		}
	}
	check(2, true)
	check(3, true)
	for _, c := range []struct {
		values url.Values
		want   bool
	}{{url.Values{}, false}, {url.Values{"enabled": {"true"}}, true}, {url.Values{}, false}} {
		w := h.request(2, "POST", path, c.values)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/account?notice=keyboard#reading-preferences" {
			t.Fatalf("save %v: status %d, location %s", c.values, w.Code, w.Header().Get("Location"))
		}
		check(2, c.want)
		check(3, true)
	}
	for _, values := range []url.Values{
		{"enabled": {"yes"}}, {"enabled": {"true", "true"}}, {"enabled": {"1"}}, {"enabled": {""}},
	} {
		if w := h.request(2, "POST", path, values); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid preference %v accepted: %d", values, w.Code)
		}
		check(2, false)
	}
	if w := h.request(0, "POST", path, url.Values{"enabled": {"true"}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Fatalf("signed-out change: status %d, location %s", w.Code, w.Header().Get("Location"))
	}
	if _, err := h.store.DB.Exec("UPDATE reading_options SET auto_read=2 WHERE user_id=2"); err == nil {
		t.Fatal("the database accepted an auto-read value other than 0 or 1")
	}
	// Turning full-story fetching on keeps the finished-story choice.
	if w := h.request(2, "POST", "/account/auto-fetch", url.Values{"enabled": {"true"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("auto-fetch change failed: %d", w.Code)
	}
	check(2, false)
}

// The story page's footer offers the one action that applies: Mark read on
// an unread story, Mark unread on a read one. Both forms are present so the
// script can switch between them without reloading.
func TestStoryFooterReadState(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	f := testSource(t, h.store, 2, "footer", false)
	id := entryID(t, h.store, f)
	story := fmt.Sprintf("/story/%d", id)
	footer := func() string {
		t.Helper()
		body := h.request(2, "GET", story, nil).Body.String()
		i := strings.Index(body, "<footer data-auto-read-end>")
		if i < 0 {
			t.Fatal("the story footer is not the end marker")
		}
		return body[i : i+strings.Index(body[i:], "</footer>")]
	}
	unread := footer()
	if !strings.Contains(unread, `data-mark-read>`) || !strings.Contains(unread, `data-mark-unread hidden>`) ||
		!strings.Contains(unread, `role="status" data-read-status></p>`) {
		t.Fatalf("an unread story's footer is wrong: %s", unread)
	}
	if page := h.request(2, "GET", story, nil).Body.String(); !strings.Contains(page, `data-auto-read="8"`) || !strings.Contains(page, `<script src="/static/auto-read.js" defer></script>`) {
		t.Fatal("an unread story does not mark itself read at its end")
	}
	if strings.Contains(h.request(2, "GET", "/", nil).Body.String(), "/static/auto-read.js") {
		t.Fatal("a shelf loads the story page's auto-read script")
	}
	if err := h.store.SetState(t.Context(), 2, id, "read", true); err != nil {
		t.Fatal(err)
	}
	read := footer()
	if !strings.Contains(read, `data-mark-read hidden>`) || !strings.Contains(read, `data-mark-unread>`) ||
		!strings.Contains(read, "You’ve read this story.") || !strings.Contains(read, `name="value" value="false"`) {
		t.Fatalf("a read story's footer is wrong: %s", read)
	}
	if strings.Contains(h.request(2, "GET", story, nil).Body.String(), "data-auto-read=") {
		t.Fatal("a read story still marks itself read")
	}
	// Mark unread from the footer returns to the story and clears the state.
	w := h.request(2, "POST", story+"/state", url.Values{"field": {"read"}, "value": {"false"}, "return_to": {story}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != story {
		t.Fatalf("mark unread: status %d, location %s", w.Code, w.Header().Get("Location"))
	}
	if !strings.Contains(footer(), `data-mark-unread hidden>`) {
		t.Fatal("Mark unread did not make the story unread")
	}
}

// Upgrading adds the preference, on, for readers who already had options.
func TestAutoReadColumnOnUpgrade(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	if _, err := s.DB.Exec("INSERT INTO reading_options(user_id,auto_fetch) VALUES(2,1)"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("ALTER TABLE reading_options DROP COLUMN auto_read; PRAGMA user_version=26"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(s.Directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	var fetch, read int
	if err := upgraded.DB.QueryRow("SELECT auto_fetch,auto_read FROM reading_options WHERE user_id=2").Scan(&fetch, &read); err != nil || fetch != 1 || read != 1 {
		t.Fatalf("upgrade: auto_fetch %d auto_read %d, %v", fetch, read, err)
	}
}
