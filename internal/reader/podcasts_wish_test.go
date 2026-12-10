//go:build !no_ssh

// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"strings"
	"testing"
	"time"
)

func TestWishShowsEpisodeLinkAndDuration(t *testing.T) {
	t.Parallel()
	store := testStore(t)
	feed := recommendationSource(t, store, 2, "ssh-radio", false)
	applyRepeatStories(t, store, feed, Entry{Key: "ep", Title: "An episode", URL: "https://example.org/ep", Body: "Notes.", Published: time.Now().Unix(), AudioURL: episodeAddress, AudioType: "audio/mpeg", AudioDuration: 3723})
	story := repeatID(t, store, feed, "ep")
	app := &App{Store: store}
	model := wishModel{app: app, ctx: t.Context(), width: 120, height: 40, account: func() (User, error) { return app.wishAccount(t.Context(), "alice") }}
	model.storyID = story
	result := model.load("", false, true)().(wishResult)
	if result.err != nil {
		t.Fatal(result.err)
	}
	model.story = result.story
	if view := model.View().Content; !strings.Contains(view, "Episode (1:02:03): "+episodeAddress) {
		t.Fatalf("SSH story did not show the episode:\n%s", view)
	}
	applyRepeatStories(t, store, feed, Entry{Key: "ep", Title: "An episode", URL: "https://example.org/ep", Body: "Notes.", Published: time.Now().Unix(), AudioURL: episodeAddress, AudioType: "audio/mpeg"})
	model.story = model.load("", false, true)().(wishResult).story
	if view := model.View().Content; !strings.Contains(view, "Episode: "+episodeAddress) || strings.Contains(view, "Episode (") {
		t.Fatalf("SSH story without a duration:\n%s", view)
	}
}
