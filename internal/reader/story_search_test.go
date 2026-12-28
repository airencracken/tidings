// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestStorySearchReadsAcrossShelvesAndKeepsPrivateCopiesPrivate(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	s := h.store
	ctx := context.Background()
	shared := testSource(t, s, 2, "scanner-journal", false)
	testSource(t, s, 3, "scanner-journal", false)
	read := entryID(t, s, shared)
	skip := entryID(t, s, testSource(t, s, 2, "scanner-skipped", false))
	savedSource := testSource(t, s, 2, "scanner-saved", false)
	saved := entryID(t, s, savedSource)
	private := entryID(t, s, testSource(t, s, 3, "scanner-private", false))
	for _, fixture := range []struct {
		id    int64
		title string
	}{
		{read, "A portable radio scanner"}, {skip, "A skipped radio scanner"},
		{saved, "A saved radio scanner"}, {private, "Another member's radio scanner"},
	} {
		if _, err := s.DB.Exec("UPDATE entries SET title=?,body='Antenna build notes' WHERE id=?", fixture.title, fixture.id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB.Exec("UPDATE feeds SET title='Field Radio Journal' WHERE id=?", shared.ID); err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct {
		id    int64
		field string
	}{{read, "read"}, {skip, "skipped"}, {saved, "saved"}} {
		if err := s.SetState(ctx, 2, change.id, change.field, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Unsubscribe(ctx, 2, savedSource.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO article_copies(user_id,entry_id,body,body_html,fetched) VALUES(?,?,?,'',0)`, 2, read, "Unique capacitor measurements"); err != nil {
		t.Fatal(err)
	}
	assertMatches := func(user int64, query string, want ...int64) {
		t.Helper()
		results, more, err := s.Entries(ctx, user, Filter{View: storySearchView, Query: query})
		if err != nil || more || len(results) != len(want) {
			t.Fatalf("search %q got %d results (more=%t, %v), want %v", query, len(results), more, err, want)
		}
		for _, id := range want {
			if !hasEntry(results, id) {
				t.Errorf("search %q missed story %d", query, id)
			}
		}
	}
	assertMatches(2, "RADIO scanner", read, skip, saved)
	assertMatches(2, "Journal antenna portable", read)
	assertMatches(2, "capacitor", read)
	assertMatches(3, "capacitor")
	assertMatches(2, "scanner %_")
	assertMatches(2, "' OR 1=1 --")
	assertMatches(2, "")
	for _, id := range []int64{read, skip, saved} {
		if _, err := s.Entry(ctx, 2, id); err != nil {
			t.Fatalf("search returned a story the reader could not open: %v", err)
		}
	}
	page := h.request(2, "GET", "/?view=search&q=portable+scanner", nil)
	if page.Code != 200 || !strings.Contains(page.Body.String(), "A portable radio scanner") || !strings.Contains(page.Body.String(), "view%3Dsearch") {
		t.Fatalf("search route did not show the story and preserve its return URL\n%s", page.Body)
	}
	if hasEntry(entries(t, s, 2, "unread"), read) {
		t.Fatal("opening search changed the story's read state")
	}
	for _, filter := range []struct {
		status, title string
		want          int64
	}{
		{"read", "A portable radio scanner", read},
		{"skipped", "A skipped radio scanner", skip},
		{"saved", "A saved radio scanner", saved},
		{"unread", "A saved radio scanner", saved},
	} {
		data, more, err := s.Entries(ctx, 2, Filter{View: storySearchView, Query: "radio scanner", SearchStatus: filter.status})
		if err != nil || more || len(data) != 1 || data[0].ID != filter.want {
			t.Fatalf("%s search did not keep its expected story: %v %t %v", filter.status, data, more, err)
		}
		page := h.request(2, "GET", "/?view=search&q=radio+scanner&status="+filter.status, nil)
		body := page.Body.String()
		if page.Code != 200 || !strings.Contains(body, filter.title) ||
			!strings.Contains(body, `value="`+filter.status+`" selected`) ||
			!strings.Contains(body, "status%3D"+filter.status) || strings.Contains(body, "Another member's radio scanner") {
			t.Fatalf("%s search lost its filter or return link: %d", filter.status, page.Code)
		}
	}
}

func TestStorySearchRouteAndQueryBoundaries(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	nav := h.request(2, "GET", "/", nil)
	if nav.Code != 200 || !strings.Contains(nav.Body.String(), `href="/?view=search"`) {
		t.Fatal("story search missing from the main navigation")
	}
	blank := h.request(2, "GET", "/?view=search", nil)
	if blank.Code != 200 || !strings.Contains(blank.Body.String(), `role="search" aria-label="Search stories"`) {
		t.Fatal("story search view does not expose the search form")
	}
	if anonymous := h.request(0, "GET", "/?view=search&q=private", nil); anonymous.Code != 303 {
		t.Fatal("story search exposed results to a signed-out user")
	}
	for _, query := range []string{"\x00", "\xff", strings.Repeat("x", 301), strings.Repeat("word ", 17)} {
		if page := h.request(2, "GET", "/?view=search&q="+url.QueryEscape(query), nil); page.Code != 400 {
			t.Fatalf("malformed search %q accepted with status %d", query, page.Code)
		}
	}
	for _, status := range []string{"unknown", "read&status=saved", "%00", "%", "%3Cscript%3E"} {
		if page := h.request(2, "GET", "/?view=search&q=radio&status="+status, nil); page.Code != 400 {
			t.Fatalf("invalid search status %q returned %d", status, page.Code)
		}
	}
	literal := h.request(2, "GET", "/?view=search&q=%3Cscript%3E", nil)
	if literal.Code != 200 || strings.Contains(literal.Body.String(), "<script>") || !strings.Contains(literal.Body.String(), "No stories match your search") {
		t.Fatal("search query did not render as escaped text")
	}
}

func FuzzStorySearchTerms(f *testing.F) {
	f.Add("radio antenna")
	f.Add("%_ ' OR 1=1")
	f.Fuzz(func(t *testing.T, input string) {
		parsed, err := parseFilter(httptest.NewRequest("GET", "/?view=search&q="+url.QueryEscape(input), nil))
		if err != nil {
			return
		}
		where, args := storyQueryWhere("base", nil, parsed.Query, 7)
		terms := strings.Fields(parsed.Query)
		if len(terms) > 16 || len(args) != 4*len(terms) || strings.Count(where, "?") != len(args) {
			t.Fatalf("unexpected search parameter count for %q", parsed.Query)
		}
		for i, term := range terms {
			if args[4*i] != term || args[4*i+1] != term || args[4*i+2] != int64(7) || args[4*i+3] != term {
				t.Fatalf("search term was not passed as bound data %q", term)
			}
		}
	})
}
