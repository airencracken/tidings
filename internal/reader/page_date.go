// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"bytes"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// A saved page shows the day its publisher says it came out. That is kept as
// a calendar day in the publisher's own words, never as an instant, so no
// time zone can move it to the day before or after.

// oldestPage is the first year a page is believed to be from.
const oldestPage = 1800

var declaredDay = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})(?:[T ](?:[01]\d|2[0-3]):[0-5]\d(?::[0-5]\d(?:\.\d{1,9})?)?\s?(?:Z|[+-]\d{2}:?\d{2})?)?$`)

// pageDay is the day in a declared date or date and time, or "" if it is
// malformed, has yet to come everywhere, or is a stand-in for no date.
func pageDay(raw string, now time.Time) string {
	found := declaredDay.FindStringSubmatch(strings.TrimSpace(raw))
	if found == nil {
		return ""
	}
	day, err := time.Parse(time.DateOnly, found[1])
	latest := now.UTC().Add(14 * time.Hour) // the furthest ahead any clock is
	if err != nil || day.Year() < oldestPage || day.After(latest) || day.Unix() == 0 {
		return ""
	}
	return found[1]
}

// pageDate is the day a page says it was published. The page's own
// article:published_time comes first, then the structured data of its main
// article, then marked-up dates in the text if they all agree: several can
// belong to other stories the page lists. A date only printed in the text is
// not used.
func pageDate(page []byte, declared string, now time.Time) string {
	marked, mixed := "", false
	z := html.NewTokenizer(bytes.NewReader(page))
	for {
		kind := z.Next()
		if kind == html.ErrorToken {
			break
		}
		if kind != html.StartTagToken && kind != html.SelfClosingTagToken {
			continue
		}
		name, more := z.TagName()
		tag := atom.Lookup(name)
		if tag != atom.Meta && tag != atom.Time {
			continue
		}
		attrs := map[string]string{}
		for more {
			var key, value []byte
			key, value, more = z.TagAttr()
			attrs[string(key)] = string(value)
		}
		if tag == atom.Meta && (strings.EqualFold(attrs["property"], "article:published_time") || strings.EqualFold(attrs["name"], "article:published_time")) {
			if day := pageDay(attrs["content"], now); day != "" {
				return day
			}
		}
		if strings.EqualFold(attrs["itemprop"], "datePublished") {
			value := attrs["content"]
			if tag == atom.Time && value == "" {
				value = attrs["datetime"]
			}
			if day := pageDay(value, now); day != "" {
				mixed = mixed || marked != "" && marked != day
				marked = day
			}
		}
	}
	if day := pageDay(declared, now); day != "" {
		return day
	}
	if mixed {
		return ""
	}
	return marked
}

// ldDate is an article object's datePublished.
func ldDate(v any) string {
	for _, item := range asList(v) {
		if s, ok := item.(string); ok {
			return s
		}
	}
	return ""
}

// PageDay is the day a saved page was published, as shown.
func (e Entry) PageDay() string {
	day, err := time.Parse(time.DateOnly, e.PageDate)
	if err != nil {
		return ""
	}
	return day.Format("Jan 2, 2006")
}
