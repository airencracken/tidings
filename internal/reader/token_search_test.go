// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/airencracken/comfylib/plaintext"
	tokens "github.com/airencracken/comfylib/token"
)

func askSearch(h *harness, raw, query string) *httptest.ResponseRecorder {
	return shelfRequest(h, http.MethodGet, "https://read.example/api/v1/search?"+query, raw, "192.0.2.1:1234")
}

func decodeSearch(t *testing.T, w *httptest.ResponseRecorder) searchItems {
	t.Helper()
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Code, w.Header(), w.Body)
	}
	var page searchItems
	decoder := json.NewDecoder(bytes.NewReader(w.Body.Bytes()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&page); err != nil || page.Items == nil {
		t.Fatal(err, w.Body)
	}
	return page
}

func TestSearchAPIContract(t *testing.T) {
	t.Parallel()
	h, story, other := sharingFixture(t)
	raw := forYouToken(t, h, 2)
	if w := askSearch(h, raw, "q=lighthouse"); w.Body.String() != "{\"items\":[],\"more\":false}\n" {
		t.Fatal("empty", w.Code, w.Body)
	}
	body := strings.Repeat("before ", 40) + "a LIGHTHOUSE\n\n<b>keeper</b> \u202ewrites " + strings.Repeat("after ", 60)
	if _, err := h.store.DB.Exec("UPDATE entries SET title='<i></i>',body=? WHERE id=?", body, story); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB.Exec("UPDATE entries SET title='The last lighthouse',body='',published=published-1000 WHERE id=?", other); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"read", "skipped"} {
		if err := h.store.SetState(t.Context(), 2, other, field, true); err != nil {
			t.Fatal(err)
		}
	}
	page := decodeSearch(t, askSearch(h, raw, "q=+Lighthouse+"))
	if len(page.Items) != 2 || page.More {
		t.Fatalf("%+v", page)
	}
	if got := page.Items[0]; got.Kind != "story" || got.ID != story || got.Page != story || got.From == "" || got.About != "Untitled story" || got.At.Location() != time.UTC ||
		!strings.Contains(got.Text, "a LIGHTHOUSE <b>keeper</b> writes") || !strings.HasPrefix(got.Text, "…") || !strings.HasSuffix(got.Text, "…") || utf8.RuneCountInString(got.Text) > forYouText {
		t.Errorf("%+v", got)
	}
	if got := page.Items[1]; got.ID != other || got.About != "The last lighthouse" || got.Text != "" {
		t.Errorf("%+v", got)
	}
	if page = decodeSearch(t, askSearch(h, raw, "q=lighthouse&limit=1")); len(page.Items) != 1 || !page.More || page.Items[0].ID != story {
		t.Fatalf("limit %+v", page)
	}
	if page = decodeSearch(t, askSearch(h, raw, "limit=2&q=lighthouse")); len(page.Items) != 2 || page.More {
		t.Fatalf("exact limit %+v", page)
	}
	if page = decodeSearch(t, askSearch(h, raw, "q=keeper+lighthouse")); len(page.Items) != 1 {
		t.Fatalf("every word %+v", page)
	}
	for _, query := range []string{"", "q=", "q=+", "q=a&q=b", "q=a&limit=0", "q=a&limit=21", "q=a&limit=02", "q=a&limit=1&limit=1", "q=%zz", "limit=2",
		"q=a&status=saved", "q=a&user=3", "q=a&page=1", "q=a%00b", "q=%ff", "q=" + strings.Repeat("x", 301), "q=" + strings.Repeat("w+", 17)} {
		if w := askSearch(h, raw, query); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d", query, w.Code)
		}
	}
	for _, query := range []string{"%", "_", "'--", `"x"`, `\`} {
		if page := decodeSearch(t, askSearch(h, raw, "q="+url.QueryEscape(query))); len(page.Items) != 0 {
			t.Errorf("%q is not literal: %+v", query, page)
		}
	}
	if w := askSearch(h, "", "q=lighthouse"); w.Code != http.StatusUnauthorized {
		t.Fatal("no token", w.Code)
	}
	if w := shelfRequest(h, http.MethodPost, "https://read.example/api/v1/search?q=a", raw, "192.0.2.1:1"); w.Code != http.StatusMethodNotAllowed {
		t.Fatal("POST", w.Code)
	}
}

// A token finds what its owner's search page finds and nothing of anybody
// else's, marks nothing, and does nothing its owner did not approve.
func TestSearchAPIKeepsItsPromises(t *testing.T) {
	t.Parallel()
	h, story, _ := sharingFixture(t)
	if _, err := h.store.DB.Exec(`INSERT INTO article_copies(user_id,entry_id,body,body_html,fetched) VALUES(2,?,'SECRET capacitor notes','',0)`, story); err != nil {
		t.Fatal(err)
	}
	alice, sam := forYouToken(t, h, 2), forYouToken(t, h, 3)
	if page := decodeSearch(t, askSearch(h, sam, "q=story")); len(page.Items) != 0 {
		t.Fatalf("another member's stories %+v", page)
	}
	if err := h.store.shareStory(t.Context(), 2, story, []int64{3}, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	for member, raw := range map[int64]string{2: alice, 3: sam} {
		for _, query := range []string{"story", "capacitor", "private", "passing along"} {
			own := h.request(member, http.MethodGet, "/?view=search&q="+url.QueryEscape(query), nil).Body.String()
			w := askSearch(h, raw, "q="+url.QueryEscape(query))
			page := decodeSearch(t, w)
			for _, id := range []int64{story, mustEntry(t, h, "A different private story")} {
				listed := false
				for _, item := range page.Items {
					listed = listed || item.ID == id
				}
				if shown := strings.Contains(own, fmt.Sprintf(`/story/%d`, id)); listed != shown {
					t.Errorf("member %d, %q, story %d: API %t, page %t", member, query, id, listed, shown)
				}
			}
			for _, private := range []string{"SECRET", `"read"`, `"saved"`, `"skipped"`, "url"} {
				if strings.Contains(w.Body.String(), private) {
					t.Errorf("a result carries %s", private)
				}
			}
		}
	}
	var marks int
	if err := h.store.DB.QueryRow("SELECT (SELECT count(*) FROM states)+(SELECT count(*) FROM shared_stories WHERE opened IS NOT NULL)").Scan(&marks); err != nil || marks != 0 {
		t.Error("searching marked a story", marks, err)
	}
	legacy := "tds_" + strings.Repeat("ab", 32)
	if _, err := h.store.DB.Exec("UPDATE reading_tokens SET digest=?,terms=1 WHERE user_id=2", tokens.Hash(legacy)); err != nil {
		t.Fatal(err)
	}
	w := askSearch(h, legacy, "q=story")
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"approval_needed"`) || strings.Contains(w.Body.String(), "passing") {
		t.Fatal("an older token", w.Code, w.Body)
	}
}

func mustEntry(t *testing.T, h *harness, title string) int64 {
	t.Helper()
	var id int64
	if err := h.store.DB.QueryRow("SELECT id FROM entries WHERE title=?", title).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// No log line has the words of a search, even when the search fails.
func TestSearchAPILeavesNoTrace(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	h, _, _ := sharingFixture(t)
	raw := forYouToken(t, h, 2)
	ask := func() {
		for _, query := range []string{"q=zanzibar", "q=zanzibar&limit=99", "q=zanzibar%00", "q=zanzibar&q=zanzibar"} {
			askSearch(h, raw, query)
			h.request(2, http.MethodGet, "/?view=search&"+query, nil)
		}
	}
	ask()
	if _, err := h.store.DB.Exec("ALTER TABLE article_copies RENAME TO gone"); err != nil {
		t.Fatal(err)
	}
	if w := askSearch(h, raw, "q=zanzibar"); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "zanzibar") {
		t.Fatal("broken database", w.Code, w.Body)
	}
	ask()
	if strings.Contains(strings.ToLower(log.String()), "zanzibar") {
		t.Error("the log has the search:", log.String())
	}
}

func FuzzPassage(f *testing.F) {
	f.Add(strings.Repeat("x ", 300)+"Needle"+strings.Repeat(" y", 300), "needle")
	f.Add("\x00\u202e<script>\xff"+strings.Repeat("İ", 600)+"é", "É")
	f.Fuzz(func(t *testing.T, text, word string) {
		got := passage(text, word, forYouText)
		if !utf8.ValidString(got) || utf8.RuneCountInString(got) > forYouText || strings.ContainsAny(got, "\x00\n\r\t\u202e") {
			t.Fatalf("passage(%q, %q) = %q", text, word, got)
		}
		line := strings.ToLower(plaintext.Line(text, len(text)))
		if q := strings.ToLower(word); len([]rune(q)) < 100 && len(strings.Fields(q)) == 1 && strings.Contains(line, q) && !strings.Contains(strings.ToLower(got), strings.TrimSpace(q)) {
			t.Fatalf("passage(%q, %q) = %q lost the match", text, word, got)
		}
	})
}
