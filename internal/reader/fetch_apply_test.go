// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"testing"
	"time"
)

// TestFetchGroupsOnlyWhenStoriesArrive shows grouping runs when a fetch adds
// a story and is skipped when a fetch only repeats known stories.
func TestFetchGroupsOnlyWhenStoriesArrive(t *testing.T) {
	s := testStore(t)
	f := recommendationSource(t, s, 2, "harbor-news", false)
	now := time.Now().Unix()
	first, update := repeatStory("ferry-original", ferryHeadline, now-60), repeatStory("ferry-update", ferryUpdate, now-30)
	applyRepeatStories(t, s, f, first)
	applyRepeatStories(t, s, f, first, update)
	groups := func() int {
		var n int
		if err := s.DB.QueryRow(`SELECT count(*) FROM story_variants`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if groups() != 1 {
		t.Fatal("a new version was not grouped")
	}
	// Remove the group by hand: a fetch of the same stories must not spend
	// time regrouping them, so the group stays gone.
	if _, err := s.DB.Exec(`DELETE FROM story_variants`); err != nil {
		t.Fatal(err)
	}
	applyRepeatStories(t, s, f, first, update)
	if groups() != 0 {
		t.Fatal("a fetch without new stories regrouped them")
	}
	// The next new story groups again.
	applyRepeatStories(t, s, f, first, update, repeatStory("ferry-later", ferryUpdate+" again", now))
	if groups() == 0 {
		t.Fatal("a fetch with a new story did not group")
	}
}
