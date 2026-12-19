// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

// jsonFeed is a JSON Feed, version 1.0 or 1.1 (https://jsonfeed.org).
type jsonFeed struct {
	Version string     `json:"version"`
	Title   string     `json:"title"`
	Items   []jsonItem `json:"items"`
}

type jsonItem struct {
	ID            json.RawMessage `json:"id"`
	URL           string          `json:"url"`
	ExternalURL   string          `json:"external_url"`
	Title         string          `json:"title"`
	ContentHTML   string          `json:"content_html"`
	ContentText   string          `json:"content_text"`
	Summary       string          `json:"summary"`
	Image         string          `json:"image"`
	BannerImage   string          `json:"banner_image"`
	DatePublished string          `json:"date_published"`
	DateModified  string          `json:"date_modified"`
	Tags          []string        `json:"tags"`
	Attachments   []struct {
		URL      string  `json:"url"`
		MimeType string  `json:"mime_type"`
		Duration float64 `json:"duration_in_seconds"`
	} `json:"attachments"`
}

// parseJSONFeed reads a JSON Feed. Each item becomes the RSS item it would
// have been, so links, keys, bodies, images, dates and episodes follow the
// same rules as every other feed.
func parseJSONFeed(data []byte, base string, now time.Time, hints feedHints) (ParsedFeed, error) {
	var feed jsonFeed
	d := json.NewDecoder(bytes.NewReader(data))
	if err := d.Decode(&feed); err != nil {
		return ParsedFeed{}, errors.New("invalid JSON feed: " + err.Error())
	}
	if !strings.HasPrefix(feed.Version, "https://jsonfeed.org/version/1") {
		return ParsedFeed{}, errors.New("this address does not contain an RSS, Atom, or JSON feed")
	}
	result := ParsedFeed{Title: cleanTitle(feed.Title, 200)}
	var items []parsedItem
	for _, item := range feed.Items {
		if len(items) >= MaxEntries {
			result.Skipped++
			continue
		}
		if p, ok := normalizeItem(item.entry(), base, base); ok {
			items = append(items, p)
		} else {
			result.Skipped++
		}
	}
	finishFeed(&result, items, time.Time{}, base, now, hints)
	return result, nil
}

// entry writes a JSON Feed item as an RSS item.
func (item jsonItem) entry() xmlEntry {
	var x xmlEntry
	id := ""
	var text string
	var number json.Number
	if json.Unmarshal(item.ID, &text) == nil {
		id = text
	} else if json.Unmarshal(item.ID, &number) == nil {
		id = number.String()
	}
	x.GUID = xmlGUID{Text: id}
	for _, link := range []string{item.URL, item.ExternalURL} {
		if strings.TrimSpace(link) != "" {
			x.Links = append(x.Links, xmlLink{Href: link})
			break
		}
	}
	if item.Title != "" {
		x.Titles = []xmlText{{Text: item.Title, Type: "text"}}
	}
	x.Encoded = item.ContentHTML
	if strings.TrimSpace(x.Encoded) == "" {
		x.Encoded = textParagraphs(item.ContentText)
	}
	if item.Summary != "" {
		x.Summaries = []xmlText{{Text: item.Summary, Type: "text"}}
	}
	if item.DatePublished != "" {
		x.Published = []xmlText{{Text: item.DatePublished}}
	}
	if item.DateModified != "" {
		x.Updated = []xmlText{{Text: item.DateModified}}
	}
	for _, image := range []string{item.Image, item.BannerImage} {
		if image != "" {
			x.Thumbnails = append(x.Thumbnails, xmlText{URL: image})
		}
	}
	for _, a := range item.Attachments {
		duration := ""
		if a.Duration > 0 {
			duration = strconv.FormatInt(int64(a.Duration), 10)
		}
		x.Enclosures = append(x.Enclosures, xmlText{URL: a.URL, Type: a.MimeType, Duration: duration})
	}
	for _, tag := range item.Tags {
		x.Categories = append(x.Categories, xmlTopic{Text: tag})
	}
	return x
}
