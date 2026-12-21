package reader

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func TestSourceDetailsRespectVisibilityAndAllowFollowing(t *testing.T) {
	t.Parallel()
	h := webHarness(t)
	private := testSource(t, h.store, 2, "alice-private-feed", false)
	shared := testSource(t, h.store, 1, "shared-feed", true)
	details := func(id int64) string { return fmt.Sprintf("/source/%d", id) }
	actions := func(id int64) string { return fmt.Sprintf("/sources/%d", id) }
	check := func(uid int64, method, path string, data url.Values, status int, fragments ...string) string {
		t.Helper()
		w := h.request(uid, method, path, data)
		if w.Code != status {
			t.Fatalf("%s %s for reader %d: got %d, want %d", method, path, uid, w.Code, status)
		}
		for _, fragment := range fragments {
			if !strings.Contains(w.Body.String(), fragment) {
				t.Fatalf("%s %s for reader %d is missing %q", method, path, uid, fragment)
			}
		}
		if uid == 3 && strings.Contains(w.Body.String(), private.URL) {
			t.Fatal("private feed URL leaked")
		}
		return w.Header().Get("Location")
	}
	check(2, "GET", details(private.ID), nil, http.StatusOK, private.Title, private.URL, "Unfollow source", "View stories", "Source rules")
	check(3, "GET", details(private.ID), nil, http.StatusNotFound)
	check(3, "POST", details(private.ID)+"/follow", nil, http.StatusNotFound)
	check(2, "GET", details(private.ID)+"?scope=household", nil, http.StatusNotFound)
	check(2, "GET", "/source/0", nil, http.StatusNotFound)
	check(2, "GET", details(shared.ID)+"/follow", nil, http.StatusMethodNotAllowed)
	check(2, "POST", details(shared.ID)+"/follow", url.Values{"csrf": {"invalid"}}, http.StatusForbidden)
	check(2, "GET", details(shared.ID)+"?scope=household", nil, http.StatusOK, "Follow source")
	check(1, "GET", details(shared.ID)+"?scope=household", nil, http.StatusOK, "Remove from household", "Household tags")
	check(2, "POST", actions(shared.ID)+"/tags", url.Values{"scope": {"household"}, "tags": {"forged"}}, http.StatusForbidden)

	if got := check(2, "POST", details(shared.ID)+"/follow", nil, http.StatusSeeOther); got != details(shared.ID)+"?notice=subscribed" {
		t.Fatalf("follow returned to %s", got)
	}
	if got := check(2, "POST", actions(shared.ID)+"/tags", url.Values{"tags": {"world news"}, "from": {"source"}}, http.StatusSeeOther); got != details(shared.ID) {
		t.Fatalf("tags returned to %s", got)
	}
	var retries sync.WaitGroup
	for range 4 {
		retries.Go(func() {
			if _, err := h.store.followSource(t.Context(), 2, shared.ID); err != nil {
				t.Error("retrying follow:", err)
			}
		})
	}
	retries.Wait()
	check(2, "GET", details(shared.ID), nil, http.StatusOK, "Unfollow source", "View stories", `value="world news"`)
	check(3, "GET", details(shared.ID), nil, http.StatusOK, "Follow source")
	if got := check(2, "POST", actions(shared.ID)+"/remove", url.Values{"from": {"source"}}, http.StatusSeeOther); got != details(shared.ID)+"?notice=removed" {
		t.Fatalf("unfollowing a household source returned to %s", got)
	}
	check(2, "GET", details(shared.ID), nil, http.StatusOK, "Follow source")

	id := entryID(t, h.store, private)
	if err := h.store.SetState(t.Context(), 2, id, "saved", true); err != nil {
		t.Fatal(err)
	}
	check(2, "POST", actions(private.ID)+"/remove", url.Values{"from": {"source"}}, http.StatusSeeOther)
	check(2, "GET", details(private.ID), nil, http.StatusOK, "Follow source")
	check(3, "GET", details(private.ID), nil, http.StatusNotFound)
	if err := h.store.SetState(t.Context(), 2, id, "saved", false); err != nil {
		t.Fatal(err)
	}
	check(2, "GET", details(private.ID), nil, http.StatusNotFound)
}
