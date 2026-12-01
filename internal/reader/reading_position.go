package reader

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

const readingPosition = "reading-position"

// readingList accepts an on-site shelf URL and its optional row candidates.
func readingList(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Opaque != "" ||
		u.EscapedPath() != "/" || strings.HasPrefix(raw, "//") || strings.ContainsAny(raw, "\\\r\n") {
		return nil
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil
	}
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
	u := url.URL{Path: fmt.Sprintf("/story/%d%s", id, action)}
	if returnTo != "" && returnTo != "/" {
		u.RawQuery = url.Values{"return_to": {returnTo}}.Encode()
	}
	return u.String()
}

func storyReturn(q url.Values) string {
	if values := q["return_to"]; len(values) == 1 {
		if shelf := readingList(values[0]); shelf != nil {
			return shelf.String()
		}
	}
	return "/"
}
