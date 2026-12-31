// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const wanderSend = "/wander/send"

// sendHarness has one small site in Wander, with a page that can be fetched.
func sendHarness(t *testing.T, status int) (*harness, *atomic.Int32) {
	t.Helper()
	asked := new(atomic.Int32)
	h, _ := pageHarness(t, func(*http.Request) (int, http.Header, string) {
		asked.Add(1)
		return status, nil, pageFixture("Pruning", "Quincewood")
	})
	site := &webSite{Site: "garden-notes.org", Title: "Garden Notes", URL: "https://garden-notes.org/", Feed: "https://garden-notes.org/feed", Small: true,
		Stories: []webStory{{"An electric tractor", "https://garden-notes.org/tractor"}}}
	h.app.smallWeb = func() (*smallWeb, error) { return newSmallWeb([]*webSite{site}), nil }
	return h, asked
}

func sendForm(more url.Values) url.Values {
	form := url.Values{"site": {"garden-notes.org"}, "url": {"https://garden-notes.org/tractor"}, "recipient": {"3"}, "note": {"You need this"}, "from": {"/wander?day=2026-12-31&step=0&site=garden-notes.org"}}
	for name, values := range more {
		if values == nil {
			form.Del(name)
		} else {
			form[name] = values
		}
	}
	return form
}

// sentRows counts what sending leaves behind.
func sentRows(t *testing.T, h *harness) int {
	t.Helper()
	return pageCount(t, h.store, "SELECT (SELECT count(*) FROM entries)+(SELECT count(*) FROM shared_stories)+(SELECT count(*) FROM article_copies)+(SELECT count(*) FROM states)+(SELECT count(*) FROM feeds)")
}

// A page found in Wander goes to someone else with its text and a note, and
// the sender stays where they were.
func TestSendAPageFromWander(t *testing.T) {
	t.Parallel()
	h, asked := sendHarness(t, http.StatusOK)
	page := h.request(2, "GET", "/wander?day=2026-12-31", nil).Body.String()
	form := regexp.MustCompile(`action="/wander/send#leg-1">(?s:.*?)</form>`).FindString(page)
	from := regexp.MustCompile(`name="from" value="([^"]*)"`).FindStringSubmatch(form)
	if from == nil || !strings.Contains(form, `name="recipient" value="3"`) || strings.Contains(form, `name="recipient" value="2"`) || asked.Load() != 0 {
		t.Fatal("Wander does not offer to send its page, or fetched it already", form)
	}
	w := h.request(2, "POST", wanderSend, sendForm(url.Values{"from": {html.UnescapeString(from[1])}}))
	if w.Code != http.StatusSeeOther || asked.Load() != 1 {
		t.Fatal(w.Code, asked.Load(), w.Body.String())
	}
	back := h.request(2, "GET", w.Header().Get("Location"), nil).Body.String()
	if !strings.Contains(w.Header().Get("Location"), "day=2026-12-31") || !strings.Contains(w.Header().Get("Location"), "site=garden-notes.org") || !strings.Contains(back, "An electric tractor") || !strings.Contains(back, "Sent. It is on their From your people shelf now.") {
		t.Error("the sender lost their place", w.Header().Get("Location"))
	}
	shelf := h.request(3, "GET", "/shared", nil).Body.String()
	if !strings.Contains(shelf, "An electric tractor") || !strings.Contains(shelf, "You need this") || !strings.Contains(shelf, "garden-notes.org") {
		t.Error("it is not on their shelf")
	}
	id := pageCount(t, h.store, "SELECT entry_id FROM shared_stories WHERE sender_id=2 AND recipient_id=3")
	story := fmt.Sprintf("/story/%d", id)
	if body := h.request(3, "GET", story, nil).Body.String(); !strings.Contains(body, "Quincewood") {
		t.Error("they cannot read the page")
	}
	if w := h.request(1, "GET", story, nil); w.Code != http.StatusNotFound {
		t.Error("someone it was not sent to can read it", w.Code)
	}
	if n := pageCount(t, h.store, "SELECT count(*) FROM states WHERE saved=1"); n != 0 {
		t.Error("sending a page saved it")
	}
	// Sending the same page again says so, and does not fetch it again.
	if w := h.request(2, "POST", wanderSend, sendForm(nil)); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "already sent") || asked.Load() != 1 {
		t.Error("sent twice", w.Code, asked.Load())
	}
	if w := h.request(2, "POST", wanderSend, sendForm(url.Values{"recipient": {"1"}})); w.Code != http.StatusSeeOther || asked.Load() != 1 || pageCount(t, h.store, "SELECT count(*) FROM entries") != 1 {
		t.Error("a second person got another copy", w.Code, asked.Load())
	}
}

// The page is kept while someone has it, and deleted after.
func TestSentPageIsNotKeptForever(t *testing.T) {
	t.Parallel()
	h, _ := sendHarness(t, http.StatusOK)
	if w := h.request(2, "POST", wanderSend, sendForm(nil)); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	later := time.Now().Add(droppedPageKept + time.Hour)
	if n, err := h.store.deleteDroppedPages(t.Context(), later); err != nil || n != 0 {
		t.Fatal("deleted while it waits to be read", n, err)
	}
	share := pageCount(t, h.store, "SELECT id FROM shared_stories")
	if w := h.request(3, "POST", fmt.Sprintf("/shared/%d/dismiss", share), nil); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if n, err := h.store.deleteDroppedPages(t.Context(), later); err != nil || n != 1 {
		t.Fatal("kept after they were done with it", n, err)
	}
}

func TestSendAPageThatCannotBeRead(t *testing.T) {
	t.Parallel()
	h, _ := sendHarness(t, http.StatusForbidden)
	w := h.request(2, "POST", wanderSend, sendForm(nil))
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "notice=wander-sent-link") {
		t.Fatal(w.Code, w.Header())
	}
	if body := h.request(2, "GET", w.Header().Get("Location"), nil).Body.String(); !strings.Contains(body, "Sent as a link") {
		t.Error("the sender is not told")
	}
	if shelf := h.request(3, "GET", "/shared", nil).Body.String(); !strings.Contains(shelf, "An electric tractor") {
		t.Error("the link did not arrive")
	}
}

// A story the sender can read already is sent as it is.
func TestSendAStoryTheSenderHas(t *testing.T) {
	t.Parallel()
	h, asked := sendHarness(t, http.StatusOK)
	id := savePageAs(t, h, 2, "https://garden-notes.org/tractor", "page-saved")
	if w := h.request(2, "POST", wanderSend, sendForm(nil)); w.Code != http.StatusSeeOther || asked.Load() != 1 {
		t.Fatal(w.Code, asked.Load())
	}
	if got := pageCount(t, h.store, "SELECT entry_id FROM shared_stories"); got != int(id) {
		t.Error("made a second copy", got, id)
	}
	if n := pageCount(t, h.store, "SELECT count(*) FROM states WHERE user_id=2 AND saved=1"); n != 1 {
		t.Error("sending took it off the Saved shelf")
	}
	// Another member's saved page is theirs: the sender gets their own.
	h2, asked2 := sendHarness(t, http.StatusOK)
	savePageAs(t, h2, 1, "https://garden-notes.org/tractor", "page-saved")
	if w := h2.request(2, "POST", wanderSend, sendForm(nil)); w.Code != http.StatusSeeOther || asked2.Load() != 2 || pageCount(t, h2.store, "SELECT count(*) FROM entries") != 2 {
		t.Error("used what another member saved", w.Code, asked2.Load())
	}
}

// Nothing is fetched or kept for a form that cannot be sent.
func TestSendFromWanderRefusesOddForms(t *testing.T) {
	t.Parallel()
	h, asked := sendHarness(t, http.StatusOK)
	many := make([]string, maxShareRecipients+1)
	for i := range many {
		many[i] = fmt.Sprint(i + 3)
	}
	for name, more := range map[string]url.Values{
		"no site": {"site": nil}, "two sites": {"site": {"garden-notes.org", "garden-notes.org"}}, "unknown site": {"site": {"other.org"}},
		"no page": {"url": nil}, "another page": {"url": {"https://garden-notes.org/private"}}, "inside": {"url": {"http://127.0.0.1/admin"}},
		"two pages": {"url": {"https://garden-notes.org/tractor", "http://127.0.0.1/"}},
		"nobody":    {"recipient": nil}, "themselves": {"recipient": {"2"}}, "twice": {"recipient": {"3", "3"}}, "a word": {"recipient": {"ryan"}},
		"below one": {"recipient": {"-3"}}, "too many": {"recipient": many}, "two notes": {"note": {"a", "b"}}, "a long note": {"note": {strings.Repeat("n", maxShareNote+1)}},
	} {
		if w := h.request(2, "POST", wanderSend, sendForm(more)); w.Code != http.StatusBadRequest {
			t.Error(name, w.Code)
		}
	}
	if asked.Load() != 0 {
		t.Error("asked a site for a form that could not be sent")
	}
	// Whether someone takes stories is only known in the end.
	if err := h.store.setAcceptsShares(t.Context(), 3, false); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"3", "99"} {
		if w := h.request(2, "POST", wanderSend, sendForm(url.Values{"recipient": {"1", who}})); w.Code != http.StatusBadRequest {
			t.Error(who, w.Code)
		}
	}
	if n := sentRows(t, h); n != 0 {
		t.Error("a refused form left rows:", n)
	}
	if w := h.request(0, "POST", wanderSend, sendForm(nil)); w.Header().Get("Location") != "/login" {
		t.Error("a guest can send", w.Code)
	}
	for _, from := range []string{"https://evil.org/wander", "//evil.org", "/admin", ""} {
		w := h.request(2, "POST", wanderSend, sendForm(url.Values{"from": {from}, "recipient": {"1"}}))
		if w.Code == http.StatusSeeOther && w.Header().Get("Location") != "/wander?notice=wander-sent" {
			t.Error("went to", w.Header().Get("Location"))
		}
	}
	// With nobody who takes stories there is nothing to offer.
	if err := h.store.setAcceptsShares(t.Context(), 1, false); err != nil {
		t.Fatal(err)
	}
	if body := h.request(2, "GET", "/wander", nil).Body.String(); strings.Contains(body, wanderSend) {
		t.Error("offers to send to nobody")
	}
}

func TestSendFromWanderIsAllOrNothing(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"feeds", "entries", "article_copies", "states", "shared_stories"} {
		h, _ := sendHarness(t, http.StatusOK)
		tasteExec(t, h.store, "CREATE TRIGGER broken AFTER INSERT ON "+table+" BEGIN SELECT RAISE(ABORT,'disk full'); END")
		if w := h.request(2, "POST", wanderSend, sendForm(url.Values{"recipient": {"1", "3"}})); w.Code != http.StatusInternalServerError {
			t.Error(table, w.Code)
		}
		if n := sentRows(t, h); n != 0 {
			t.Errorf("a failure in %s left %d rows", table, n)
		}
	}
}

func TestTrailPagesCanBeSent(t *testing.T) {
	t.Parallel()
	h := wanderHarness(t, smallSite("start", "site03.example"))
	body := h.request(2, "GET", "/wander/start.example?trail=start.example,site03.example", nil).Body.String()
	for n := 1; n <= 2; n++ {
		if !strings.Contains(body, fmt.Sprintf(`action="/wander/send#leg-%d"`, n)) || strings.Count(body, fmt.Sprintf(`id="share-note-%d"`, n)) != 1 {
			t.Error("no way to send leg", n)
		}
	}
}
