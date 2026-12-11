// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func BenchmarkInterestFields(b *testing.B) {
	interests := readingInterests([]string{"antennas", "synthesizers", "darkroom", "botany", "electronic music", "astronomy", "landscape photography", "cameras", "compilers", "raspberry pi", "travel", "sensors"})
	body := strings.Repeat("Catching the overnight train, we left the platforms behind and watched the city disappear. ", 90)
	b.ReportAllocs()
	for b.Loop() {
		bestTopicMatch(interests, storyFields("A new railway", []string{"Exploration"}, body, ""))
	}
}

func TestLearnedPhraseAndPin(t *testing.T) {
	h := webHarness(t)
	now := time.Now().Add(-time.Second)
	f := recommendationSource(t, h.store, 2, "studio", false)
	for _, title := range []string{"Landscape photography basics", "Try landscape photography outdoors"} {
		id := recommendationStory(t, h.store, f.ID, 0, title, now)
		if err := h.store.recordStoryVisit(t.Context(), 2, id, now); err != nil {
			t.Fatal(err)
		}
	}
	recommendationStory(t, h.store, f.ID, 0, "Landscape photography in winter", now)
	recommendationStory(t, h.store, f.ID, 0, "A political landscape changes", now)
	interest := func(uid int64) string { return h.request(uid, "GET", "/?view=interests", nil).Body.String() }
	before := interest(2)
	if !strings.Contains(before, "Save landscape photography") || !strings.Contains(before, "Landscape photography in winter") || strings.Contains(before, "A political landscape changes") || strings.Contains(interest(3), "landscape photography") {
		t.Fatal("wrong learned phrase or visibility")
	}
	saved := h.request(2, "POST", "/sources/search/save", url.Values{"interest": {"landscape photography"}, "from": {"interests"}})
	after := interest(2)
	if saved.Code != 303 || strings.Contains(after, "Save landscape photography") || !strings.Contains(after, "Remove landscape photography") || !strings.Contains(after, "Matches “landscape photography” in the headline") {
		t.Fatal("saving did not promote the learned phrase")
	}
}
