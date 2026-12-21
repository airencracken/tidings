package reader

import (
	"regexp"
	"strings"
	"testing"
)

// Phones fold the shelves behind one line that names the open shelf. Both
// copies list the same links.
func TestShelfMenuNamesTheOpenShelf(t *testing.T) {
	h := webHarness(t)
	links := regexp.MustCompile(`<a href="([^"]+)"`)
	for path, want := range map[string]string{"/": "Unread stories", "/?view=all": "All stories", "/?view=saved": "Saved for later", "/?view=skipped": "Skipped stories", "/?view=interests": "Interest matches"} {
		body := h.request(2, "GET", path, nil).Body.String()
		if !strings.Contains(body, "<summary><span>Shelf</span> "+want+"</summary>") {
			t.Errorf("%s: the folded shelves do not say %q", path, want)
		}
		_, wide, _ := strings.Cut(body, `<aside class="shelves">`)
		wide, rest, _ := strings.Cut(wide, "</aside>")
		phone, _, _ := strings.Cut(rest, "</details>")
		a, b := links.FindAllString(wide, -1), links.FindAllString(phone, -1)
		if len(a) < 8 || strings.Join(a, "\n") != strings.Join(b, "\n") {
			t.Errorf("%s: the two shelf lists differ:\n%v\n%v", path, a, b)
		}
	}
}
