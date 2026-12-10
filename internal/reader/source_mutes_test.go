// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSourceMutesStayPrivateAndKeepSearchAndSaved(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	feed := recommendationSource(t, h.store, 2, "lots-of-listings", false)
	peer := recommendationSource(t, h.store, 2, "occasional-listings", false)
	if err := h.store.Subscribe(t.Context(), 3, []Feed{feed}, false); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	muted := recommendationStory(t, h.store, feed.ID, 0, "Coupé for sale", now)
	if _, err := h.store.DB.Exec("UPDATE entries SET body='This car has a dual-clutch transmission.' WHERE id=?", muted); err != nil {
		t.Fatal(err)
	}
	other := recommendationStory(t, h.store, peer.ID, 0, "A review of dual clutch gearboxes", now)
	allowed := recommendationStory(t, h.store, feed.ID, 0, "New clutch for a manual car", now)
	path := fmt.Sprintf("/sources/%d/mutes", feed.ID)
	w := h.request(2, http.MethodPost, path, url.Values{"phrases": {"Dual clutch\r\nDUAL-CLUTCH"}})
	if w.Code != http.StatusSeeOther {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, view := range []string{"unread", "all"} {
		list := entries(t, h.store, 2, view)
		if len(list) != 2 || !slices.ContainsFunc(list, func(e Entry) bool { return e.ID == allowed }) ||
			!slices.ContainsFunc(list, func(e Entry) bool { return e.ID == other }) {
			t.Fatal("rule crossed the source boundary or hid the wrong article", view, list)
		}
		if list := entries(t, h.store, 3, view); len(list) != 2 {
			t.Fatal("another subscriber inherited the mute", list)
		}
	}
	if w := h.request(3, http.MethodGet, path, nil); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "Dual clutch") {
		t.Fatal("settings exposed another reader's phrases")
	}
	if w := h.request(3, http.MethodPost, fmt.Sprintf("/sources/%d/mutes", peer.ID), url.Values{"phrases": {"anything"}}); w.Code != http.StatusNotFound {
		t.Fatal("could set mutes for an unfollowed source", w.Code)
	}
	for _, bad := range []url.Values{{"phrases": {"a", "b"}}, {"phrases": {"\x00"}}, {"phrases": {strings.Repeat("a", 81)}}} {
		if w := h.request(2, http.MethodPost, path, bad); w.Code != http.StatusBadRequest {
			t.Fatal("invalid rule accepted", w.Code)
		}
	}
	if _, phrases, _, err := h.store.sourceRules(t.Context(), 2, feed.ID); err != nil || !slices.Equal(phrases, []string{"Dual clutch"}) {
		t.Fatal("failed replacement changed the saved rule", phrases, err)
	}
	if err := h.store.SetState(t.Context(), 2, muted, "saved", true); err != nil {
		t.Fatal(err)
	}
	if got := entries(t, h.store, 2, "saved"); len(got) != 1 || got[0].ID != muted {
		t.Fatal("saved lost a story", got)
	}
	if list, _, err := h.store.Entries(t.Context(), 2, Filter{View: storySearchView, Query: "Coupé"}); err != nil || len(list) != 1 || list[0].ID != muted {
		t.Fatal("search lost a muted story", list, err)
	}
	if w := h.request(2, http.MethodPost, path, url.Values{"phrases": {""}}); w.Code != http.StatusSeeOther || len(entries(t, h.store, 2, "all")) != 3 {
		t.Fatal("clearing a rule did not restore the source's stories", w.Code)
	}
}

func TestSourceMuteSchemaRejectsInvalidRules(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	f := recommendationSource(t, s, 2, "schema-source", false)
	for _, invalid := range []string{"{bad json", `{"phrase":"mute"}`, `[1,1,1,1,1,1,1,1,1,1,1,1,1]`} {
		if _, err := s.DB.Exec("INSERT INTO source_mutes VALUES(?,?,?)", 2, f.ID, invalid); err == nil {
			t.Fatal("schema accepted invalid data", invalid)
		}
	}
	if _, err := s.DB.Exec(`INSERT INTO source_mutes VALUES(?,?,?)`, 3, f.ID, `["word"]`); err == nil {
		t.Fatal("schema accepted a mute without its subscription")
	}
}
