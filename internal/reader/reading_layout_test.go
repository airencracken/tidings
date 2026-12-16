package reader

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestReadingLayoutPersistsForOnlyTheCurrentReader(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	const path = "/account/layout"
	checkWidth := func(uid int64, page, width string) {
		t.Helper()
		w := h.request(uid, "GET", page, nil)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `data-page-width="`+width+`"`) {
			t.Fatalf("page %s for reader %d: expected width %s, status %d", page, uid, width, w.Code)
		}
	}
	story := fmt.Sprintf("/story/%d", entryID(t, h.store, testSource(t, h.store, 2, "layout", false)))
	checkWidth(2, "/", "standard")
	checkWidth(2, story, "standard")
	for _, width := range []string{"full", "wide", "standard"} {
		w := h.request(2, "POST", path, url.Values{"page_width": {width}, "return_to": {"/?view=saved"}})
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/?notice=layout&view=saved" {
			t.Fatalf("save %s: status %d, location %s", width, w.Code, w.Header().Get("Location"))
		}
		checkWidth(2, w.Header().Get("Location"), width)
		checkWidth(2, story, width)
		checkWidth(3, "/", "standard")
	}
	for _, values := range []url.Values{
		{}, {"page_width": {"100vw"}}, {"page_width": {"wide", "full"}},
	} {
		w := h.request(2, "POST", path, values)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid layout accepted: %v, status %d", values, w.Code)
		}
		checkWidth(2, "/", "standard")
	}
	if w := h.request(2, "POST", path, url.Values{"page_width": {"wide"}, "csrf": {"invalid"}}); w.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF protection, status %d", w.Code)
	}
	if w := h.request(0, "POST", path, url.Values{"page_width": {"wide"}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Fatalf("unauthenticated layout update: status %d, location %s", w.Code, w.Header().Get("Location"))
	}
	if w := h.request(2, "POST", path, url.Values{"page_width": {"full"}, "return_to": {"//example.org/escape"}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/account?notice=layout#display-settings" {
		t.Fatalf("unsafe layout return: status %d, location %s", w.Code, w.Header().Get("Location"))
	}
	if _, err := h.store.DB.Exec("UPDATE reader_layouts SET page_width='invalid' WHERE user_id=2"); err == nil {
		t.Fatal("database accepted a width outside the supported values")
	}
	checkWidth(2, "/account", "full")
}
