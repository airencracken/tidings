package reader

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/airencracken/comfylib/navigation"
)

const readingPosition = "reading-position"

// readingList accepts an on-site shelf URL and its optional row candidates.
func readingList(raw string) *url.URL {
	u := navigation.Local(raw)
	if u == nil || u.Path != "/" {
		return nil
	}
	q := u.Query()
	if u.Fragment != "" && (u.Fragment != readingPosition || len(resumeCandidates(q)) == 0) {
		return nil
	}
	return u
}

func resumeCandidates(q url.Values) []int64 {
	values := q["resume"]
	if len(values) != 1 || len(values[0]) > 59 {
		return nil
	}
	parts := strings.Split(values[0], ",")
	if len(parts) > 3 {
		return nil
	}
	ids := make([]int64, 0, len(parts))
	for _, part := range parts {
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || id < 1 || strconv.FormatInt(id, 10) != part {
			return nil
		}
		ids = append(ids, id)
	}
	return ids
}

func resumeStory(entries []Entry, candidates []int64) int64 {
	for _, id := range candidates {
		for _, entry := range entries {
			if entry.ID == id {
				return id
			}
		}
	}
	return 0
}

func readingReturns(shelf *url.URL, entries []Entry) map[int64]string {
	targets := make(map[int64]string, len(entries))
	q := shelf.Query()
	link := url.URL{Path: "/", Fragment: readingPosition}
	for i, entry := range entries {
		ids := strconv.FormatInt(entry.ID, 10)
		// Prefer the next story when a change removes this row. At the end,
		// or when the next row has also gone away, return to the previous one.
		if i+1 < len(entries) {
			ids += "," + strconv.FormatInt(entries[i+1].ID, 10)
		}
		if i > 0 {
			ids += "," + strconv.FormatInt(entries[i-1].ID, 10)
		}
		q.Set("resume", ids)
		link.RawQuery = q.Encode()
		targets[entry.ID] = link.String()
	}
	return targets
}

func storyLocation(id int64, action, returnTo string) string {
	path := fmt.Sprintf("/story/%d%s", id, action)
	if returnTo == "/" {
		return path
	}
	return navigation.Link(path, returnTo)
}

// shelfPages are the finite pages outside the reading table that a story
// can return to.
var shelfPages = map[string]string{lookPath: "Worth a look", "/shared": "From your people", "/shared/sent": "stories you sent", "/highlights": "your highlights", "/listening": "Listening"}

func shelfPageBack(raw string) *url.URL {
	u := navigation.Local(raw)
	if u == nil || u.RawQuery != "" || u.Fragment != "" || shelfPages[u.Path] == "" {
		return nil
	}
	return u
}

// backLabel names a story's return destination for its breadcrumb.
func backLabel(raw string) string {
	if u := followingBack(raw); u != nil {
		if strings.HasPrefix(u.Path, "/following/names/") {
			return "the name you follow"
		}
		return "followed story"
	}
	if u := shelfPageBack(raw); u != nil {
		return shelfPages[u.Path]
	}
	return "your reading table"
}

func storyReturn(q url.Values) string {
	if values := q["return_to"]; len(values) == 1 {
		if following := followingBack(values[0]); following != nil {
			return following.String()
		}
		if shelf := shelfPageBack(values[0]); shelf != nil {
			return shelf.String()
		}
		if shelf := readingList(values[0]); shelf != nil {
			return shelf.String()
		}
	}
	return "/"
}

// Recheck the viewer's shelf instead of following the untrusted resume IDs.
func (a *App) storyNeighbors(r *http.Request, id int64, back string) (previous, next string) {
	shelf := readingList(back)
	if shelf == nil || shelf.Fragment != readingPosition {
		return "", ""
	}
	query := shelf.Query()
	candidates := resumeCandidates(query)
	if len(candidates) == 0 || candidates[0] != id {
		return "", ""
	}
	query.Del("resume")
	shelf.RawQuery, shelf.Fragment = query.Encode(), ""
	filter, err := parseFilter(&http.Request{URL: shelf})
	if err != nil {
		return "", ""
	}
	user := current(r).User
	if filter.View == "group" && !user.GroupOptin {
		return "", ""
	}
	if filter.GroupID > 0 {
		group, err := a.Store.Group(r.Context(), user, filter.GroupID)
		if err != nil || (group.Household && !user.GroupOptin) {
			return "", ""
		}
	}
	entries, more, err := a.Store.Entries(r.Context(), user.ID, filter)
	if err != nil {
		return "", ""
	}
	for index, entry := range entries {
		if entry.ID != id {
			continue
		}
		returns := readingReturns(shelf, entries)
		if index > 0 {
			id := entries[index-1].ID
			previous = storyLocation(id, "", returns[id])
		} else if filter.Page > 0 {
			previous = a.neighboringPageStory(r, shelf, entry, filter.Page, false)
		}
		if index+1 < len(entries) {
			id := entries[index+1].ID
			next = storyLocation(id, "", returns[id])
		} else if more && filter.Page < 10000 {
			next = a.neighboringPageStory(r, shelf, entry, filter.Page, true)
		}
		return previous, next
	}
	return "", ""
}

func (a *App) neighboringPageStory(r *http.Request, shelf *url.URL, edge Entry, page int, older bool) string {
	link := *shelf
	query := link.Query()
	query.Set("cursor", fmt.Sprintf("%d:%d", edge.Published, edge.ID))
	if older {
		query.Set("direction", "older")
		page++
	} else {
		query.Set("direction", "newer")
		page--
	}
	query.Set("page", strconv.Itoa(page))
	link.RawQuery = query.Encode()
	filter, err := parseFilter(&http.Request{URL: &link})
	if err != nil {
		return ""
	}
	entries, _, err := a.Store.Entries(r.Context(), current(r).User.ID, filter)
	if err != nil || len(entries) == 0 {
		return ""
	}
	index := 0
	if !older {
		index = len(entries) - 1
	}
	id := entries[index].ID
	return storyLocation(id, "", readingReturns(&link, entries)[id])
}
