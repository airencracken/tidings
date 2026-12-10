//go:build !no_ssh

// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"strings"
	"testing"
	"time"
)

func TestWishSharedShelf(t *testing.T) {
	t.Parallel()
	store := testStore(t)
	feed := testSource(t, store, 2, "alice-ssh-feed", false)
	story := entryID(t, store, feed)
	if err := store.shareStory(t.Context(), 2, story, []int64{3}, "Worth\nyour time", time.Now()); err != nil {
		t.Fatal(err)
	}
	app := &App{Store: store}
	shelf := -1
	for i, candidate := range wishShelves {
		if candidate.id == sharedShelfView {
			shelf = i
		}
	}
	if shelf < 0 {
		t.Fatal("SSH reader has no From your people shelf")
	}
	model := wishModel{app: app, ctx: t.Context(), width: 120, height: 24, shelf: shelf, account: func() (User, error) { return app.wishAccount(t.Context(), "bob") }}
	result := model.load("", false, false)().(wishResult)
	if result.err != nil || len(result.entries) != 1 || result.entries[0].ID != story {
		t.Fatalf("shared shelf over SSH: %v %v", result.entries, result.err)
	}
	model.entries = result.entries
	view := model.View().Content
	if !strings.Contains(view, "From your people") || !strings.Contains(view, "(from alice: Worth your time)") {
		t.Fatalf("SSH shelf did not show the sender and note:\n%s", view)
	}
	model.storyID = story
	if result := model.load("", false, true)().(wishResult); result.err != nil || result.story.ID != story {
		t.Fatalf("recipient could not open the sent story over SSH: %v", result.err)
	}
	var opened int
	if err := store.DB.QueryRow("SELECT count(*) FROM shared_stories WHERE opened IS NOT NULL").Scan(&opened); err != nil || opened != 1 {
		t.Fatal("opening over SSH was not recorded")
	}
}
