// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/airencracken/comfylib/plaintext"
	tokens "github.com/airencracken/comfylib/token"
)

const forYouAPI = "/api/v1/for-you"

func forYouToken(t *testing.T, h *harness, member int64) string {
	t.Helper()
	raw, err := h.store.replaceReadingToken(t.Context(), member, newReadingTokenGrant())
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func askForYou(h *harness, raw, query string) *httptest.ResponseRecorder {
	return shelfRequest(h, http.MethodGet, "https://read.example"+forYouAPI+query, raw, "192.0.2.1:1234")
}

func decodeForYou(t *testing.T, w *httptest.ResponseRecorder) forYouPage {
	t.Helper()
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Code, w.Header(), w.Body)
	}
	var page forYouPage
	decoder := json.NewDecoder(bytes.NewReader(w.Body.Bytes()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&page); err != nil || page.Items == nil {
		t.Fatal(err, w.Body)
	}
	return page
}

func TestForYouContract(t *testing.T) {
	t.Parallel()
	h, story, other := sharingFixture(t)
	raw := forYouToken(t, h, 3)
	if w := askForYou(h, raw, ""); w.Body.String() != "{\"items\":[],\"more\":false}\n" {
		t.Fatal("empty", w.Code, w.Body)
	}
	now := time.Now()
	note := "For the weekend:\n\nif x < 3 and y > 2, <b>go</b>"
	if err := h.store.shareStory(t.Context(), 2, story, []int64{3}, note, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	first := mustShareID(t, h.store, 3)
	if err := h.store.shareStory(t.Context(), 2, other, []int64{3}, strings.Repeat("long ", 100), now); err != nil {
		t.Fatal(err)
	}
	page := decodeForYou(t, askForYou(h, raw, ""))
	if len(page.Items) != 2 || page.More {
		t.Fatalf("%+v", page)
	}
	if got := page.Items[1]; got.Kind != "story" || got.ID != first || got.Page != story || got.From != "alice" || got.About != "A story worth passing along" ||
		got.Text != "For the weekend: if x < 3 and y > 2, <b>go</b>" || !got.At.Equal(now.Add(-time.Minute).Truncate(time.Second)) {
		t.Fatalf("%+v", got)
	}
	if got := page.Items[0].Text; utf8.RuneCountInString(got) > forYouText || !strings.HasSuffix(got, "…") {
		t.Fatalf("long note %q", got)
	}
	if page = decodeForYou(t, askForYou(h, raw, "?limit=1")); len(page.Items) != 1 || !page.More || page.Items[0].Page != other {
		t.Fatalf("limit %+v", page)
	}
	if page = decodeForYou(t, askForYou(h, raw, "?limit=2")); len(page.Items) != 2 || page.More {
		t.Fatalf("exact limit %+v", page)
	}
	for _, query := range []string{"limit=0", "limit=21", "limit=02", "limit=1&limit=1", "limit=%zz", "limit=1&user=2", "user=2", "shelf=shared"} {
		if w := askForYou(h, raw, "?"+query); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", query, w.Code)
		}
	}
	if w := askForYou(h, "", ""); w.Code != http.StatusUnauthorized {
		t.Fatal("no token", w.Code)
	}
	w := shelfRequest(h, http.MethodGet, "http://read.example"+forYouAPI, raw, "192.0.2.1:1234")
	if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "approval_needed") {
		t.Fatal("plain HTTP", w.Code, w.Body)
	}
}

// Asking changes nothing; opening or dismissing the story takes it away, and
// so does withdrawing it or suspending its sender.
func TestForYouLeavesOnlyWhenDealtWith(t *testing.T) {
	t.Parallel()
	h, story, other := sharingFixture(t)
	raw := forYouToken(t, h, 3)
	share := func(entry int64, sent time.Time) {
		t.Helper()
		if err := h.store.shareStory(t.Context(), 2, entry, []int64{3}, "", sent); err != nil {
			t.Fatal(err)
		}
	}
	waiting := func(want int, when string) {
		t.Helper()
		if page := decodeForYou(t, askForYou(h, raw, "")); len(page.Items) != want {
			t.Fatalf("%s: %d waiting, want %d", when, len(page.Items), want)
		}
	}
	share(story, time.Now())
	share(other, time.Now())
	for range 3 {
		waiting(2, "asking")
	}
	if n := shareCount(t, h.store, "opened IS NOT NULL OR dismissed=1"); n != 0 {
		t.Fatal("asking marked a story", n)
	}
	var read int
	if err := h.store.DB.QueryRow("SELECT count(*) FROM states WHERE user_id=3").Scan(&read); err != nil || read != 0 {
		t.Fatal("asking wrote reading state", read, err)
	}
	if w := h.request(3, http.MethodGet, fmt.Sprintf("/story/%d?return_to=%%2Fshared", story), nil); w.Code != http.StatusOK {
		t.Fatal("open", w.Code)
	}
	waiting(1, "after opening")
	if err := h.store.dismissShare(t.Context(), 3, mustShareID(t, h.store, 3)); err != nil {
		t.Fatal(err)
	}
	waiting(0, "after dismissing")
	share(other, time.Now().Add(-forYouAge+time.Minute))
	waiting(1, "almost two weeks later")
	if _, err := h.store.DB.Exec("UPDATE users SET suspended=1 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	waiting(0, "a suspended sender")
	if _, err := h.store.DB.Exec("UPDATE users SET suspended=0 WHERE id=2; UPDATE shared_stories SET sent=sent-120"); err != nil {
		t.Fatal(err)
	}
	waiting(0, "after two weeks")
}

// Each member's token lists exactly what was sent to that member.
func TestForYouProperty(t *testing.T) {
	t.Parallel()
	h, story, other := sharingFixture(t)
	members := []int64{1, 2, 3}
	raw := map[int64]string{}
	for _, member := range members {
		raw[member] = forYouToken(t, h, member)
	}
	random := rand.New(rand.NewPCG(5, 6))
	type sent struct {
		id, to int64
		gone   bool
	}
	var all []sent
	for step := range 120 {
		switch from, to := members[random.IntN(3)], members[random.IntN(3)]; {
		case random.IntN(3) > 0 && from != to:
			before := shareCount(t, h.store, "1")
			err := h.store.shareStory(t.Context(), from, []int64{story, other}[random.IntN(2)], []int64{to}, fmt.Sprint("note ", step), time.Now())
			if err == nil && shareCount(t, h.store, "1") == before+1 {
				all = append(all, sent{id: mustShareID(t, h.store, to), to: to})
			}
		case len(all) > 0:
			i := random.IntN(len(all))
			_ = h.store.dismissShare(t.Context(), all[i].to, all[i].id) // it may be dismissed already
			all[i].gone = true
		}
		for _, member := range members {
			want := []int64{}
			for _, share := range slices.Backward(all) {
				if share.to == member && !share.gone {
					want = append(want, share.id)
				}
			}
			got := []int64{}
			for _, item := range decodeForYou(t, askForYou(h, raw[member], "?limit=20")).Items {
				got = append(got, item.ID)
			}
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Fatalf("step %d, member %d: %v, want %v", step, member, got, want)
			}
		}
	}
	if len(all) < 10 {
		t.Fatal("the test sent too little", len(all))
	}
}

// A token approved before senders and notes could be read is not widened: it
// still reads shelves, says what it may do in the words its owner approved,
// and reads the rest only once the member connects again.
func TestOlderReadingTokensAreNotWidened(t *testing.T) {
	t.Parallel()
	h, story, _ := sharingFixture(t)
	if err := h.store.shareStory(t.Context(), 2, story, []int64{3}, "a private note", time.Now()); err != nil {
		t.Fatal(err)
	}
	legacy := "tds_" + strings.Repeat("ab", 32)
	if _, err := h.store.DB.Exec("INSERT INTO reading_tokens(user_id,digest) VALUES(3,?)", tokens.Hash(legacy)); err != nil {
		t.Fatal(err)
	}
	w := askForYou(h, legacy, "")
	var refusal struct{ Error, Message string }
	if err := json.Unmarshal(w.Body.Bytes(), &refusal); err != nil || w.Code != http.StatusForbidden || refusal.Error != "approval_needed" || refusal.Message == "" ||
		strings.Contains(w.Body.String(), "alice") || strings.Contains(w.Body.String(), "private note") || w.Header().Get("WWW-Authenticate") != "" {
		t.Fatal("an older token", w.Code, w.Body, err)
	}
	if w := shelfRequest(h, http.MethodGet, "https://read.example"+shelfAPI+"?shelf=shared", legacy, "192.0.2.1:1"); w.Code != http.StatusOK {
		t.Fatal("an older token lost its shelves", w.Code)
	}
	current, _ := TokenScopes.Lookup(ScopeRead)
	page := h.request(3, http.MethodGet, "/account/reading-token", nil).Body.String()
	if !strings.Contains(page, shelvesOnly) || strings.Contains(page, current.Description) || !strings.Contains(page, "connect again from Overlook") {
		t.Fatal("the connection page overstates an older token")
	}
	created := h.request(3, http.MethodPost, "/account/reading-token", url.Values{"action": {"create"}, "current": {testPassword}}).Body.String()
	if !strings.Contains(created, current.Description) || strings.Contains(created, "connect again from Overlook") {
		t.Fatal("the connection page understates a new token")
	}
	raw := "tds_" + strings.SplitN(strings.SplitN(created, `value="tds_`, 2)[1], `"`, 2)[0]
	if page := decodeForYou(t, askForYou(h, raw, "")); len(page.Items) != 1 || page.Items[0].Text != "a private note" {
		t.Fatalf("after approving again: %+v", page)
	}
	for _, words := range []string{"who sent you a story", "their note", "opened", "Search every story you can open"} {
		if !strings.Contains(current.Description, words) {
			t.Errorf("the approval does not mention %q", words)
		}
	}
}

func TestReadingTokenTermsMigration(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	if _, err := s.replaceReadingToken(t.Context(), 2, newReadingTokenGrant()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("ALTER TABLE reading_tokens DROP COLUMN terms; PRAGMA user_version=30"); err != nil {
		t.Fatal(err)
	}
	path := s.Directory
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	var terms, version int
	if err := upgraded.DB.QueryRow("SELECT terms,(SELECT user_version FROM pragma_user_version) FROM reading_tokens WHERE user_id=2").Scan(&terms, &version); err != nil ||
		terms != tokenTermsShelves || version != currentSchema {
		t.Fatal("upgrade", terms, version, err)
	}
	if _, err := upgraded.DB.Exec("UPDATE reading_tokens SET terms=0"); err == nil {
		t.Fatal("the table accepted terms 0")
	}
}

func FuzzForYouText(f *testing.F) {
	f.Add("a note", 10)
	f.Add("\x00\u202e<script>\xff"+strings.Repeat("x", 600), 280)
	f.Fuzz(func(t *testing.T, note string, limit int) {
		limit = 2 + (limit&0x3ff)%400
		got := noteText(note, limit)
		if whole := plaintext.Line(note, len(note)); (got != whole) != strings.HasSuffix(got, "…") && !strings.Contains(note, "…") {
			t.Fatalf("noteText(%q, %d) = %q does not say it was cut", note, limit, got)
		}
		if !utf8.ValidString(got) || utf8.RuneCountInString(got) > limit || strings.ContainsAny(got, "\x00\n\r\t\u202e") {
			t.Fatalf("noteText(%q, %d) = %q", note, limit, got)
		}
	})
}
