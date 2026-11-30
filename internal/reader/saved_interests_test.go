// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestSavedInterestsArePrivateAndSearchOnlyOnSubmit(t *testing.T) {
	h := webHarness(t)
	search, err := newInterestSearch("https://search.example.org/search")
	if err != nil {
		t.Fatal(err)
	}
	h.app.interestSearch = search
	requests := 0
	search.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		if err := r.ParseForm(); err != nil || r.PostForm.Get("q") != "film photography in Taipei RSS" && r.PostForm.Get("q") != "RSS feeds RSS" {
			t.Errorf("unexpected provider query %v", r.PostForm)
		}
		return interestResponse(r, http.StatusOK, `{"results":[]}`), nil
	})
	values := url.Values{"interest": {"film photography in Taipei"}}
	save, remove := "/sources/search/save", "/sources/search/remove"
	if got := h.request(2, "POST", save, url.Values{"interest": {""}}); got.Code != http.StatusBadRequest {
		t.Fatal("empty interest accepted", got.Code)
	}
	if got := h.request(2, "POST", save, url.Values{"interest": {"x"}, "scope": {"household"}}); got.Code != http.StatusForbidden {
		t.Fatal("household interest accepted on a private route", got.Code)
	}
	if got := h.request(2, "POST", save, values); got.Code != http.StatusSeeOther {
		t.Fatal("save failed", got.Code)
	}
	if got := h.request(2, "GET", "/sources", nil); !strings.Contains(got.Body.String(), "Find feeds for film photography in Taipei") {
		t.Fatal("saved phrase did not appear")
	}
	if got := h.request(3, "GET", "/sources", nil); strings.Contains(got.Body.String(), "film photography in Taipei") || requests != 0 {
		t.Fatal("saved phrase exposed to another reader or sent on page load")
	}
	if got := h.request(2, "POST", "/sources/search", values); got.Code != http.StatusOK || requests != 1 {
		t.Fatal("rerunning a saved query failed", got.Code, requests)
	}
	if got := h.request(2, "POST", "/admin/interest-provider/check", nil); got.Code != http.StatusForbidden || requests != 1 {
		t.Fatal("member could run a provider probe", got.Code)
	}
	if got := h.request(1, "POST", "/admin/interest-provider/check", nil); got.Code != http.StatusSeeOther || requests != 2 {
		t.Fatal("owner could not run a provider probe", got.Code)
	}
	if got := h.request(1, "GET", "/admin", nil); !strings.Contains(got.Body.String(), "responded to the last check") {
		t.Fatal("owner could not see the provider status")
	}
	if got := h.request(2, "POST", remove, values); got.Code != http.StatusSeeOther {
		t.Fatal("remove failed", got.Code)
	}
	if found, err := h.store.savedInterests(t.Context(), 2); len(found) != 0 || err != nil {
		t.Fatal("removed interest persisted", found, err)
	}
}

func TestSavedInterestLimitAndSchema(t *testing.T) {
	h := webHarness(t)
	for index := range maxSavedInterests {
		if err := h.store.saveInterest(t.Context(), 2, fmt.Sprintf("interest %d", index)); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.store.saveInterest(t.Context(), 2, "interest 0"); err != nil {
		t.Fatal("saving the existing interest should be idempotent", err)
	}
	if err := h.store.saveInterest(t.Context(), 2, "one over"); !errors.Is(err, errSavedInterestLimit) {
		t.Fatal("limit was not enforced", err)
	}
	if found, err := h.store.savedInterests(t.Context(), 2); len(found) != maxSavedInterests || err != nil {
		t.Fatal("limit failure altered the set", found, err)
	}
	for _, stmt := range []string{
		"INSERT INTO saved_interests VALUES(2,'')",
		"INSERT INTO saved_interests VALUES(2,'interest 0')",
		"INSERT INTO saved_interests VALUES(99999,'orphan')",
	} {
		if _, err := h.store.DB.Exec(stmt); err == nil {
			t.Errorf("invalid row accepted: %s", stmt)
		}
	}
}

func TestConcurrentSavedInterestsRespectTheLimit(t *testing.T) {
	h := webHarness(t)
	const total = maxSavedInterests + 8
	results := make(chan error, total)
	for i := range total {
		go func() {
			results <- h.store.saveInterest(t.Context(), 2, fmt.Sprintf("interest %d", i))
		}()
	}
	var saved, refused int
	for range total {
		switch err := <-results; {
		case err == nil:
			saved++
		case errors.Is(err, errSavedInterestLimit):
			refused++
		default:
			t.Errorf("could not complete a save: %v", err)
		}
	}
	if saved != maxSavedInterests || refused != total-maxSavedInterests {
		t.Fatalf("saved %d and rejected %d interests", saved, refused)
	}
}
