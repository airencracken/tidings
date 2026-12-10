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

func TestSourceKeepRulesPreviewAndUnclearShelf(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	source := recommendationSource(t, h.store, 2, "car-listings", false)
	if err := h.store.Subscribe(t.Context(), 3, []Feed{source}, false); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	manual := recommendationStory(t, h.store, source.ID, 0, "Red roadster manual transmission", now)
	auto := recommendationStory(t, h.store, source.ID, 0, "Automatic transmission coupe with manual transmission mode", now)
	unknown := recommendationStory(t, h.store, source.ID, 0, "Blue estate wagon", now)
	urlPath := fmt.Sprintf("/sources/%d/mutes", source.ID)
	rules := url.Values{"phrases": {"automatic transmission"}, "keep": {"manual transmission"}, "action": {"preview"}}
	w := h.request(2, http.MethodPost, urlPath, rules)
	for _, label := range []string{"Preview of recent stories", ">Hidden<", ">Unclear<", ">Shown<"} {
		if w.Code != 200 || !strings.Contains(w.Body.String(), label) {
			t.Fatalf("rule preview lacks %s, status %d", label, w.Code)
		}
	}
	if all := entries(t, h.store, 2, "all"); len(all) != 3 {
		t.Fatal("preview persisted the proposed filters")
	}
	rules.Del("action")
	if w := h.request(2, "POST", urlPath, rules); w.Code != 303 {
		t.Fatalf("save source rules: %d", w.Code)
	}
	if all := entries(t, h.store, 2, "all"); len(all) != 1 || all[0].ID != manual {
		t.Fatalf("keep or exclusion rules classified the wrong stories: %v", all)
	}
	if review := entries(t, h.store, 2, sourceReviewView); len(review) != 1 || review[0].ID != unknown {
		t.Fatalf("unclear shelf was wrong: %v", review)
	}
	if w := h.request(2, "GET", fmt.Sprintf("/?view=unclear&feed=%d", source.ID), nil); w.Code != 200 ||
		!strings.Contains(w.Body.String(), "Blue estate wagon") || strings.Contains(w.Body.String(), "Automatic transmission coupe") {
		t.Fatalf("unclear shelf route: %d", w.Code)
	}
	if all := entries(t, h.store, 3, "all"); len(all) != 3 || len(entries(t, h.store, 3, sourceReviewView)) != 0 {
		t.Fatal("a subscriber inherited another account's rules")
	}
	if err := h.store.SetState(t.Context(), 2, auto, "saved", true); err != nil || len(entries(t, h.store, 2, "saved")) != 1 {
		t.Fatal("rules hid an explicitly saved story", err)
	}
	if got, _, err := h.store.Entries(t.Context(), 2, Filter{View: storySearchView, Query: "estate"}); err != nil || !slices.ContainsFunc(got, func(e Entry) bool { return e.ID == unknown }) {
		t.Fatal("rule excluded Search results", err)
	}
	bad := url.Values{"phrases": {""}, "keep": {"manual", "stick"}}
	if w := h.request(2, "POST", urlPath, bad); w.Code != 400 || len(entries(t, h.store, 2, "all")) != 1 {
		t.Fatal("invalid keep rules partially replaced mutes", w.Code)
	}
	if _, err := h.store.DB.Exec("UPDATE source_keeps SET phrases='{}'"); err == nil {
		t.Fatal("schema accepted a non-array rule")
	}
	if w := h.request(2, "POST", urlPath, url.Values{"phrases": {"automatic transmission"}, "keep": {""}}); w.Code != 303 ||
		len(entries(t, h.store, 2, sourceReviewView)) != 0 || len(entries(t, h.store, 2, "all")) != 2 {
		t.Fatal("clearing the keep rules did not restore the excluded stories", w.Code)
	}
}
