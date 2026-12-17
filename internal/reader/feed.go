package reader

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"github.com/airencracken/comfylib/ui"
	"html"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/airencracken/comfylib/publicweb"
	"golang.org/x/net/html/charset"
	"golang.org/x/net/idna"
)

const MaxFeedBytes = 4 << 20
const MaxEntries = 1000

type Entry struct {
	ID        int64  `json:"id"`
	FeedID    int64  `json:"feed_id"`
	Key       string `json:"key"`
	Title     string `json:"title"`
	URL       string `json:"url"`
	Body      string `json:"body"`
	BodyHTML  string `json:"body_html,omitempty"`
	FullStory bool   `json:"full_story,omitempty"`
	// PartialStory marks a fetched copy the publisher sent only the opening
	// of; DeclaredWords is the length the publisher gave for the whole.
	PartialStory  bool `json:"partial_story,omitempty"`
	DeclaredWords int  `json:"declared_words,omitempty"`
	// SourceFetch labels a story whose source sends only openings or
	// refuses full-story fetches; see sourceFetchLabel.
	SourceFetch    string `json:"-"`
	articleBlocked bool
	ImageURL       string `json:"image_url,omitempty"`
	Published      int64  `json:"published"`
	Read           bool   `json:"read"`
	Saved          bool   `json:"saved"`
	// Skipped is omitted when false, so exports without skips still import
	// into earlier Tidings versions, and older exports import here.
	Skipped              bool     `json:"skipped,omitempty"`
	Source               string   `json:"source"`
	Category             string   `json:"category"`
	Topics               []string `json:"-"`
	RecommendationReason string   `json:"-"`
	// ViaShare marks a story the reader can open only because another
	// member sent it to them.
	ViaShare bool `json:"-"`
	// AudioURL, AudioType and AudioDuration describe a podcast episode the
	// feed attached. Members' browsers play it from the publisher.
	AudioURL      string `json:"-"`
	AudioType     string `json:"-"`
	AudioDuration int64  `json:"-"`

	OtherVersions []StoryVersion `json:"-"`
}

type ParsedFeed struct {
	Title   string
	Entries []Entry
	// Skipped counts items Tidings could not use: no usable link, or past
	// MaxEntries. Each is a story nobody will see, so the Fetching page
	// shows the count.
	Skipped int
}
type xmlText struct {
	Text     string `xml:",chardata"`
	Inner    string `xml:",innerxml"`
	Type     string `xml:"type,attr"`
	URL      string `xml:"url,attr"`
	Medium   string `xml:"medium,attr"`
	Duration string `xml:"duration,attr"`
}

func (t xmlText) value() string {
	if strings.EqualFold(t.Type, "xhtml") {
		return plainText(t.Inner, 64000)
	}
	return plainText(t.Text, 64000)
}

func (t xmlText) raw() string {
	if strings.EqualFold(t.Type, "text") {
		return html.EscapeString(t.Text)
	}
	if strings.EqualFold(t.Type, "xhtml") {
		return t.Inner
	}
	return t.Text
}

type xmlLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr"`
	Text string `xml:",chardata"`
}
type xmlTopic struct {
	Term  string `xml:"term,attr"`
	Label string `xml:"label,attr"`
	Text  string `xml:",chardata"`
}

// xmlGUID is an RSS guid and its isPermaLink attribute.
type xmlGUID struct {
	Text      string `xml:",chardata"`
	PermaLink string `xml:"isPermaLink,attr"`
}

type xmlEntry struct {
	Title       xmlText   `xml:"title"`
	Links       []xmlLink `xml:"link"`
	GUID        xmlGUID   `xml:"guid"`
	ID          string    `xml:"id"`
	Description string    `xml:"description"`
	Summary     xmlText   `xml:"summary"`
	Contents    []xmlText `xml:"content"`
	Thumbnails  []xmlText `xml:"thumbnail"`
	Enclosures  []xmlText `xml:"enclosure"`
	MediaGroup  struct {
		Thumbnails []xmlText `xml:"thumbnail"`
		Contents   []xmlText `xml:"content"`
	} `xml:"group"`
	Encoded    string     `xml:"encoded"`
	PubDate    string     `xml:"pubDate"`
	Published  string     `xml:"published"`
	Updated    string     `xml:"updated"`
	Date       string     `xml:"date"`
	Categories []xmlTopic `xml:"category"`
	Subjects   []xmlTopic `xml:"subject"`
	// Duration is itunes:duration.
	Duration string `xml:"duration"`
}

// WebURL validates and normalizes an address on the public web with
// publicweb.String. An internationalized host name is first written in its
// punycode form, which is how it is looked up and how Tidings stores it, so
// feeds and links on such hosts keep working.
func WebURL(raw string) (string, error) {
	if len(raw) > publicweb.MaxLength {
		return "", publicweb.ErrTooLong
	}
	if u, err := url.Parse(strings.TrimSpace(raw)); err == nil {
		if host := u.Hostname(); host != "" && !asciiOnly(host) {
			ascii, err := idna.Lookup.ToASCII(host)
			if err != nil {
				return "", publicweb.ErrHost
			}
			raw = strings.Replace(raw, host, ascii, 1)
		}
	}
	return publicweb.String(raw)
}

// cleanWebAddress reports whether s is already an address WebURL returns
// unchanged: public, and normalized.
func cleanWebAddress(s string) bool {
	clean, err := WebURL(s)
	return err == nil && clean == s
}

// asciiOnly reports whether s has only ASCII bytes.
func asciiOnly(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func plainText(s string, limit int) string { return extractText(s, limit, false) }

func ParseFeed(data []byte, base string, now time.Time) (ParsedFeed, error) {
	var result ParsedFeed
	if len(data) > MaxFeedBytes {
		return result, errors.New("feed is larger than " + ui.Size(MaxFeedBytes))
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	d.CharsetReader = charset.NewReaderLabel
	root := ""
	depth := 0
	channel := false
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return ParsedFeed{}, fmt.Errorf("invalid feed XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.Directive:
			return ParsedFeed{}, errors.New("XML directives are not supported")
		case xml.StartElement:
			depth++
			if depth == 1 && root != "" {
				return ParsedFeed{}, errors.New("feed must contain one XML root")
			}
			if depth > 32 {
				return ParsedFeed{}, errors.New("feed nesting is too deep")
			}
			if root == "" {
				root = t.Name.Local
				if root != "rss" && root != "feed" && root != "RDF" {
					return result, errors.New("this address does not contain an RSS or Atom feed")
				}
				continue
			}
			if t.Name.Local == "channel" {
				channel = true
			}
			if t.Name.Local == "title" && ((root == "feed" && depth == 2) || (channel && depth == 3)) {
				var title xmlText
				if err = d.DecodeElement(&title, &t); err != nil {
					return ParsedFeed{}, err
				}
				result.Title = plainText(title.value(), 200)
				depth--
			}
			if (t.Name.Local == "item" && (root == "rss" || root == "RDF")) || (t.Name.Local == "entry" && root == "feed" && depth == 2) {
				var item xmlEntry
				if err = d.DecodeElement(&item, &t); err != nil {
					return ParsedFeed{}, err
				}
				depth--
				if len(result.Entries) >= MaxEntries {
					result.Skipped++
					continue
				}
				if e, ok := normalizeEntry(item, base, now); ok {
					result.Entries = append(result.Entries, e)
				} else {
					result.Skipped++
				}
			}
		case xml.EndElement:
			depth--
			if t.Name.Local == "channel" {
				channel = false
			}
		case xml.CharData:
			if depth == 0 && strings.TrimSpace(string(t)) != "" {
				return ParsedFeed{}, errors.New("text outside the feed root")
			}
		}
	}
	if root == "" || depth != 0 {
		return ParsedFeed{}, errors.New("empty or incomplete feed")
	}
	if result.Title == "" {
		u, _ := url.Parse(base)
		if u != nil {
			result.Title = u.Hostname()
		}
	}
	return result, nil
}

// feedZones are the zone names RFC 822 and common feeds use. Go's parser
// would read an unknown name as UTC, so these are replaced with offsets.
var feedZones = map[string]string{"UT": "+0000", "UTC": "+0000", "GMT": "+0000", "Z": "+0000",
	"EST": "-0500", "EDT": "-0400", "CST": "-0600", "CDT": "-0500", "MST": "-0700", "MDT": "-0600", "PST": "-0800", "PDT": "-0700",
	"BST": "+0100", "CET": "+0100", "CEST": "+0200", "AEST": "+1000", "AEDT": "+1100", "JST": "+0900", "IST": "+0530"}

// feedDates are the layouts feedDate tries after removing any weekday and
// replacing a zone name. Day "2" also reads two-digit days.
var feedDates = []string{
	time.RFC3339Nano, "2006-01-02T15:04:05.999999999-0700", "2006-01-02T15:04Z07:00", "2006-01-02T15:04-0700",
	"2 Jan 2006 15:04:05 -0700", "2 Jan 2006 15:04 -0700", "2 Jan 06 15:04:05 -0700", "2 Jan 06 15:04 -0700",
	"2 January 2006 15:04:05 -0700", "02-Jan-06 15:04:05 -0700", "02-Jan-2006 15:04:05 -0700",
	"2006-01-02 15:04:05 -0700", "2006-01-02 15:04:05-07:00",
}

// feedLocalDates have no zone at all and are read as UTC.
var feedLocalDates = []string{"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02"}

// feedDate reads a feed's publication date in the forms publishers use:
// RFC 822 and 1123 with or without a weekday, one- or two-digit days,
// optional seconds and named zones, RFC 850, and ISO 8601 with or without
// an offset. It reports false for anything else, or for dates before 1970
// or after 9999.
func feedDate(raw string) (time.Time, bool) {
	raw = strings.Join(strings.Fields(raw), " ")
	if raw == "" || len(raw) > 64 {
		return time.Time{}, false
	}
	if comma := strings.IndexByte(raw, ','); comma > 0 && comma <= len("Wednesday") {
		raw = strings.TrimSpace(raw[comma+1:])
	}
	if space := strings.LastIndexByte(raw, ' '); space > 0 {
		if offset, ok := feedZones[strings.ToUpper(raw[space+1:])]; ok {
			raw = raw[:space+1] + offset
		}
	}
	for _, layout := range feedDates {
		if t, err := time.Parse(layout, raw); err == nil {
			return sensibleFeedDate(t)
		}
	}
	for _, layout := range feedLocalDates {
		if t, err := time.ParseInLocation(layout, raw, time.UTC); err == nil {
			return sensibleFeedDate(t)
		}
	}
	return time.Time{}, false
}

func sensibleFeedDate(t time.Time) (time.Time, bool) {
	if t.Year() < 1970 || t.Year() > 9999 {
		return time.Time{}, false
	}
	return t, true
}

func normalizeEntry(x xmlEntry, base string, now time.Time) (Entry, bool) {
	raw := ""
	for _, l := range x.Links {
		if l.Rel == "alternate" || l.Rel == "" {
			raw = l.Href
			if raw == "" {
				raw = strings.TrimSpace(l.Text)
			}
			break
		}
	}
	// An RSS item may give its address only as a permalink guid, which is
	// what isPermaLink means when it is absent or true.
	if raw == "" && !strings.EqualFold(strings.TrimSpace(x.GUID.PermaLink), "false") {
		if guid := strings.TrimSpace(x.GUID.Text); strings.HasPrefix(strings.ToLower(guid), "http://") || strings.HasPrefix(strings.ToLower(guid), "https://") {
			raw = guid
		}
	}
	u, err := url.Parse(raw)
	if err != nil || raw == "" {
		return Entry{}, false
	}
	b, err := url.Parse(base)
	if err != nil {
		return Entry{}, false
	}
	link, err := WebURL(b.ResolveReference(u).String())
	if err != nil {
		return Entry{}, false
	}
	title := plainText(x.Title.value(), 500)
	if title == "" {
		title = "Untitled story"
	}
	body := x.Encoded
	if body == "" {
		for _, content := range x.Contents {
			if content.URL == "" {
				body = content.raw()
				break
			}
		}
	}
	if body == "" {
		body = x.Description
	}
	if body == "" {
		body = x.Summary.raw()
	}
	stamp := now
	for _, rawDate := range []string{x.Published, x.PubDate, x.Date, x.Updated} {
		if t, ok := feedDate(rawDate); ok {
			stamp = t
			break
		}
	}
	if stamp.After(now) {
		stamp = now
	}
	key := x.GUID.Text
	if key == "" {
		key = x.ID
	}
	if key == "" {
		key = link
	}
	sum := sha256.Sum256([]byte(key))
	audio := entryEpisode(x, base)
	return Entry{AudioURL: audio.URL, AudioType: audio.Type, AudioDuration: audio.Duration, Key: hex.EncodeToString(sum[:]), Title: title, URL: CleanArticleURL(link), BodyHTML: articleHTML(body, link, func(address string) string { return address }), Body: readerText(body, 64000), ImageURL: entryImage(x, body, base), Published: stamp.Unix(), Topics: publisherTopics(x)}, true
}
