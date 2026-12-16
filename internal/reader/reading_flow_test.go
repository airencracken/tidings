// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"net/http"
	"strings"
	"testing"
)

// Shelves have no control that marks every story on the page read: one
// click there could hide a page of stories nobody looked at.
func TestShelvesOfferNoMarkPageRead(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	testSource(t, h.store, 2, "first", false)
	testSource(t, h.store, 2, "second", false)
	for _, path := range []string{"/", "/?view=all", "/?view=saved", "/?view=skipped", "/?view=interests"} {
		w := h.request(2, "GET", path, nil)
		body := w.Body.String()
		if w.Code != http.StatusOK || strings.Contains(body, "Mark this page read") {
			t.Fatalf("%s offers to mark the whole page read, status %d", path, w.Code)
		}
		if strings.Contains(body, `action="/read-page"`) {
			t.Fatalf("%s posts to /read-page without a story group", path)
		}
	}
	if w := h.request(2, "GET", "/", nil); !strings.Contains(w.Body.String(), "story-row") {
		t.Fatal("the unread shelf lost its stories")
	}
}
