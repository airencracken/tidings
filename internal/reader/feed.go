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
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/airencracken/comfylib/publicweb"
	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/charset"
	"golang.org/x/net/idna"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	textunicode "golang.org/x/text/encoding/unicode"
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
	TopicsBy             string   `json:"-"`
	RecommendationReason string   `json:"-"`
	// ViaShare marks a story the reader can open only because another
	// member sent it to them.
	ViaShare bool `json:"-"`
	// SavedPage marks a web page a member saved by its address, not a story
	// from a feed.
	SavedPage bool `json:"-"`
	// PageDate is the day a saved page says it was published, as
	// 2006-01-02. Published is when it was saved.
	PageDate string `json:"page_date,omitempty"`
	// AudioURL, AudioType and AudioDuration describe a podcast episode the
	// feed attached. Members' browsers play it from the publisher.
	AudioURL      string `json:"-"`
	AudioType     string `json:"-"`
	AudioDuration int64  `json:"-"`

	OtherVersions []StoryVersion `json:"-"`

	// legacyKeys are the keys earlier Tidings versions stored this story
	// under; ApplyFetch adopts a row stored under one instead of adding a
	// second copy. linkKeyed marks a story keyed on its address because the
	// feed gave no guid or id.
	legacyKeys []string
	linkKeyed  bool
}

type ParsedFeed struct {
	Title   string
	Entries []Entry
	// Skipped counts items Tidings could not use: no usable link, a key
	// another item in the same fetch already has, or past MaxEntries. Each
	// is a story nobody will see, so the Fetching page shows the count.
	Skipped int
}

// Namespaces of the feed vocabularies themselves. An element in any other
// namespace, such as itunes:title or media:description, is an extension and
// only fills in when the feed's own element is missing or blank.
const (
	atomNS   = "http://www.w3.org/2005/Atom"
	rss10NS  = "http://purl.org/rss/1.0/"
	rss090NS = "http://my.netscape.com/rdf/simple/0.9/"
	itunesNS = "http://www.itunes.com/dtds/podcast-1.0.dtd"
)

func coreElement(name xml.Name) bool {
	switch name.Space {
	case "", atomNS, rss10NS, rss090NS, "http://backend.userland.com/rss2":
		return true
	}
	return false
}

type xmlText struct {
	XMLName  xml.Name
	Text     string `xml:",chardata"`
	Inner    string `xml:",innerxml"`
	Type     string `xml:"type,attr"`
	URL      string `xml:"url,attr"`
	Href     string `xml:"href,attr"`
	Medium   string `xml:"medium,attr"`
	Duration string `xml:"duration,attr"`
	Width    string `xml:"width,attr"`
	Height   string `xml:"height,attr"`
	Class    string `xml:"class,attr"`
}

func (t xmlText) blank() bool {
	return strings.TrimSpace(t.Text) == "" && strings.TrimSpace(t.Inner) == ""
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

// coreFirst lists the elements with text, the feed's own elements first and
// extensions after, each group in document order.
func coreFirst(items []xmlText) []xmlText {
	var core, extension []xmlText
	for _, item := range items {
		if item.blank() {
			continue
		}
		if coreElement(item.XMLName) {
			core = append(core, item)
		} else {
			extension = append(extension, item)
		}
	}
	return append(core, extension...)
}

// preferred returns the first element coreFirst gives.
func preferred(items []xmlText) (xmlText, bool) {
	if list := coreFirst(items); len(list) > 0 {
		return list[0], true
	}
	return xmlText{}, false
}

type xmlLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr"`
	Base string `xml:"http://www.w3.org/XML/1998/namespace base,attr"`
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

// xmlEntry is one RSS item or Atom entry. Fields that several vocabularies
// share a local name with are slices, so the feed's own element can win
// over itunes:, media: and other extensions whatever order they come in.
type xmlEntry struct {
	Base         string    `xml:"http://www.w3.org/XML/1998/namespace base,attr"`
	Titles       []xmlText `xml:"title"`
	Links        []xmlLink `xml:"link"`
	OrigLinks    []xmlText `xml:"origLink"`
	GUID         xmlGUID   `xml:"guid"`
	IDs          []xmlText `xml:"id"`
	Descriptions []xmlText `xml:"description"`
	Summaries    []xmlText `xml:"summary"`
	Contents     []xmlText `xml:"content"`
	Thumbnails   []xmlText `xml:"thumbnail"`
	Enclosures   []xmlText `xml:"enclosure"`
	Images       []xmlText `xml:"image"`
	MediaGroup   struct {
		Thumbnails   []xmlText `xml:"thumbnail"`
		Contents     []xmlText `xml:"content"`
		Descriptions []xmlText `xml:"description"`
	} `xml:"group"`
	Encoded    string     `xml:"encoded"`
	PubDate    []xmlText  `xml:"pubDate"`
	Published  []xmlText  `xml:"published"`
	Updated    []xmlText  `xml:"updated"`
	Date       []xmlText  `xml:"date"`
	Categories []xmlTopic `xml:"category"`
	Subjects   []xmlTopic `xml:"subject"`
	// Duration is itunes:duration.
	Duration string `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd duration"`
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

// titleMarkup matches the inline tags publishers put in RSS titles. A title
// with none of them is plain text, so "Why <dialog> beats modals" and
// "Avoid <script> in templates" keep their words.
var titleMarkup = regexp.MustCompile(`(?i)</?(a|abbr|b|big|br|cite|code|del|em|font|i|ins|kbd|mark|q|s|small|span|strike|strong|sub|sup|time|tt|u|wbr)(\s[^<>]*)?/?>`)

// titleText reads a story or feed title. The XML parser has already decoded
// it once. Atom's type="html" and "xhtml" titles, and titles without a type
// that hold real inline markup, such as PLOS's <i>Drosophila</i>, are read
// as HTML. A title of type "text" is used as it stands. Any other title
// has its HTML character references decoded, since publishers routinely
// escape titles twice; it is never read as HTML.
func titleText(t xmlText, limit int) string {
	kind := strings.ToLower(strings.TrimSpace(t.Type))
	var s string
	switch {
	case kind == "xhtml":
		s = markupText(t.Inner)
	case kind == "html" || kind == "text/html":
		s = markupText(t.Text)
	case kind == "text" || kind == "text/plain":
		s = t.Text
	case titleMarkup.MatchString(t.Text):
		s = markupText(t.Text)
	default:
		s = html.UnescapeString(t.Text)
	}
	return cleanTitle(s, limit)
}

// markupText returns the text of an HTML fragment, dropping tags. Script
// and style contents are dropped only when the element is closed, so a
// stray "<script>" in prose does not swallow the words after it.
func markupText(s string) string {
	lower := strings.ToLower(s)
	closedScript := strings.Contains(lower, "</script")
	closedStyle := strings.Contains(lower, "</style")
	z := xhtml.NewTokenizer(strings.NewReader(s))
	var b strings.Builder
	skip := ""
	for {
		kind := z.Next()
		if kind == xhtml.ErrorToken {
			break
		}
		t := z.Token()
		switch kind {
		case xhtml.StartTagToken:
			if (t.Data == "script" && closedScript) || (t.Data == "style" && closedStyle) {
				skip = t.Data
			}
			if t.Data == "br" {
				b.WriteByte(' ')
			}
		case xhtml.EndTagToken:
			if t.Data == skip {
				skip = ""
			}
		case xhtml.TextToken:
			if skip == "" {
				b.WriteString(t.Data)
			}
		}
		if b.Len() > 1<<20 {
			break
		}
	}
	return b.String()
}

// cleanTitle collapses whitespace and control characters and limits a
// title to limit characters. It never reads the title as HTML.
func cleanTitle(s string, limit int) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || r == utf8.RuneError
	}), " ")
	if runes := []rune(s); len(runes) > limit {
		s = strings.TrimSpace(string(runes[:limit]))
	}
	return s
}

// textParagraphs turns plain text, such as a YouTube description, into
// HTML that keeps each line as its own paragraph.
func textParagraphs(s string) string {
	var b strings.Builder
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			b.WriteString("<p>" + html.EscapeString(line) + "</p>")
		}
	}
	return b.String()
}

// feedHints are what the HTTP response says about a feed: the charset of
// its Content-Type, and its Last-Modified and Date headers.
type feedHints struct {
	Charset  string
	Modified time.Time
	Served   time.Time
}

// parsedItem is an entry before its date is settled: zone-less dates wait
// until the whole feed is read so the publisher's offset can be inferred.
type parsedItem struct {
	entry    Entry
	stamp    time.Time
	dated    bool
	zoneless bool
}

func ParseFeed(data []byte, base string, now time.Time) (ParsedFeed, error) {
	return parseFeed(data, base, now, feedHints{})
}

func parseFeed(data []byte, base string, now time.Time, hints feedHints) (ParsedFeed, error) {
	var result ParsedFeed
	if len(data) > MaxFeedBytes {
		return result, errors.New("feed is larger than " + ui.Size(MaxFeedBytes))
	}
	data, err := feedBytes(data, hints.Charset)
	if err != nil {
		return result, err
	}
	if trimmed := bytes.TrimSpace(data); len(trimmed) > 0 && trimmed[0] == '{' {
		return parseJSONFeed(trimmed, base, now, hints)
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	d.CharsetReader = charset.NewReaderLabel
	root := ""
	depth := 0
	channel := false
	feedBase := base
	var items []parsedItem
	var built time.Time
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
					return result, errors.New("this address does not contain an RSS, Atom, or JSON feed")
				}
				feedBase = resolveBase(feedBase, xmlBase(t))
				continue
			}
			if t.Name.Local == "channel" && depth == 2 {
				channel = true
				feedBase = resolveBase(feedBase, xmlBase(t))
			}
			feedLevel := (root == "feed" && depth == 2) || (channel && depth == 3)
			if feedLevel && t.Name.Local == "title" && coreElement(t.Name) {
				var title xmlText
				if err = d.DecodeElement(&title, &t); err != nil {
					return ParsedFeed{}, err
				}
				result.Title = titleText(title, 200)
				depth--
				continue
			}
			if feedLevel && coreElement(t.Name) && (t.Name.Local == "lastBuildDate" || t.Name.Local == "updated") {
				var stamp string
				if err = d.DecodeElement(&stamp, &t); err != nil {
					return ParsedFeed{}, err
				}
				if when, zoned, ok := feedDateZone(stamp); ok && !zoned && when.After(built) {
					built = when
				}
				depth--
				continue
			}
			if (t.Name.Local == "item" && (root == "rss" || root == "RDF")) || (t.Name.Local == "entry" && root == "feed" && depth == 2) {
				var item xmlEntry
				if err = d.DecodeElement(&item, &t); err != nil {
					return ParsedFeed{}, err
				}
				depth--
				if len(items) >= MaxEntries {
					result.Skipped++
					continue
				}
				if p, ok := normalizeItem(item, base, feedBase); ok {
					items = append(items, p)
				} else {
					result.Skipped++
				}
			}
		case xml.EndElement:
			depth--
			if t.Name.Local == "channel" && depth == 1 {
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
	finishFeed(&result, items, built, base, now, hints)
	return result, nil
}

// finishFeed settles each entry's date, drops repeated keys, and names an
// untitled feed after its host.
func finishFeed(result *ParsedFeed, items []parsedItem, built time.Time, base string, now time.Time, hints feedHints) {
	newest := built
	for _, item := range items {
		if item.zoneless && item.stamp.After(newest) {
			newest = item.stamp
		}
	}
	offset := time.Duration(0)
	if !newest.IsZero() {
		offset = publisherOffset(newest, hints, now)
	}
	seen := map[string]bool{}
	for _, item := range items {
		e := item.entry
		if seen[e.Key] {
			// Two items with one key would be stored as one story, the
			// second overwriting the first; count it so the loss shows.
			result.Skipped++
			continue
		}
		seen[e.Key] = true
		stamp := now
		if item.dated {
			stamp = item.stamp
			if item.zoneless {
				stamp = stamp.Add(-offset)
			}
		}
		if stamp.After(now) {
			stamp = now
		}
		e.Published = stamp.Unix()
		result.Entries = append(result.Entries, e)
	}
	if result.Title == "" {
		u, _ := url.Parse(base)
		if u != nil {
			result.Title = u.Hostname()
		}
	}
}

// publisherOffset infers the UTC offset of a publisher whose feed gives
// times without a zone. newest is the latest such time, read as UTC. A
// feed's newest time cannot be later than the response that carries it, so
// a newest time ahead of Last-Modified or Date is the publisher's offset:
// the smallest whole or half hour that brings it back. A newest time
// exactly a half-hour multiple behind Last-Modified is a publisher west of
// UTC. Anything else, or an offset outside -12 to +14 hours, gives 0 and
// the times stay UTC.
func publisherOffset(newest time.Time, hints feedHints, now time.Time) time.Duration {
	served := hints.Served
	if served.IsZero() {
		served = now
	}
	const step = 30 * time.Minute
	if modified := hints.Modified; !modified.IsZero() && !modified.After(served.Add(time.Minute)) {
		diff := newest.Sub(modified)
		if diff > 5*time.Minute {
			offset := (diff + step - 1) / step * step
			if offset <= 14*time.Hour && offset-diff <= 20*time.Minute {
				return offset
			}
		}
		if diff < 0 {
			offset := diff.Round(step)
			if gap := diff - offset; offset >= -12*time.Hour && gap >= -time.Second && gap <= time.Second {
				return offset
			}
		}
	}
	if diff := newest.Sub(served); diff > 5*time.Minute {
		if offset := (diff + step - 1) / step * step; offset <= 14*time.Hour {
			return offset
		}
	}
	return 0
}

// xmlBase returns an element's xml:base attribute.
func xmlBase(t xml.StartElement) string {
	for _, attr := range t.Attr {
		if attr.Name.Space == "http://www.w3.org/XML/1998/namespace" && attr.Name.Local == "base" {
			return attr.Value
		}
	}
	return ""
}

// resolveBase applies an xml:base value to the base it appears under. A
// value that does not parse, or resolves to anything but a web address,
// leaves the base as it was.
func resolveBase(base, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return base
	}
	b, err := url.Parse(base)
	if err != nil {
		return base
	}
	r, err := url.Parse(ref)
	if err != nil {
		return base
	}
	resolved := b.ResolveReference(r)
	if resolved.Scheme != "http" && resolved.Scheme != "https" {
		return base
	}
	return resolved.String()
}

// feedBytes prepares a feed for the XML decoder: it drops a UTF-8 byte
// order mark, converts UTF-16 with a byte order mark, and converts a feed
// without an encoding declaration from the charset its Content-Type names.
// A feed with neither that is not UTF-8 is read as Windows-1252, the
// common case of a Latin-1 site that never says so.
func feedBytes(data []byte, httpCharset string) ([]byte, error) {
	var utf16 encoding.Encoding
	switch {
	case bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}):
		return data[3:], nil
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}):
		utf16 = textunicode.UTF16(textunicode.LittleEndian, textunicode.ExpectBOM)
	case bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		utf16 = textunicode.UTF16(textunicode.BigEndian, textunicode.ExpectBOM)
	}
	if utf16 != nil {
		converted, err := utf16.NewDecoder().Bytes(data)
		if err != nil {
			return nil, errors.New("feed is not valid UTF-16")
		}
		return dropDeclaredEncoding(converted), nil
	}
	if declaredEncoding(data) != "" {
		return data, nil
	}
	label := strings.ToLower(strings.Trim(strings.TrimSpace(httpCharset), `"'`))
	if label != "" && label != "utf-8" && label != "utf8" && label != "us-ascii" {
		if enc, _ := charset.Lookup(label); enc != nil {
			converted, err := enc.NewDecoder().Bytes(data)
			if err != nil {
				return nil, fmt.Errorf("feed is not valid %s", label)
			}
			return converted, nil
		}
	}
	if label == "" && !utf8.Valid(data) {
		if converted, err := charmap.Windows1252.NewDecoder().Bytes(data); err == nil {
			return converted, nil
		}
	}
	return data, nil
}

var xmlDeclaration = regexp.MustCompile(`^\s*<\?xml\s[^>]*?\?>`)
var declarationEncoding = regexp.MustCompile(`\sencoding\s*=\s*["']([^"']*)["']`)

// declaredEncoding returns the encoding an XML declaration names, or "".
func declaredEncoding(data []byte) string {
	head := data[:min(len(data), 512)]
	declaration := xmlDeclaration.Find(head)
	if declaration == nil {
		return ""
	}
	if m := declarationEncoding.FindSubmatch(declaration); m != nil {
		return strings.TrimSpace(string(m[1]))
	}
	return ""
}

// dropDeclaredEncoding removes the encoding from an XML declaration, once
// the bytes have been converted to UTF-8.
func dropDeclaredEncoding(data []byte) []byte {
	head := data[:min(len(data), 512)]
	loc := xmlDeclaration.FindIndex(head)
	if loc == nil {
		return data
	}
	declaration := declarationEncoding.ReplaceAll(data[loc[0]:loc[1]], nil)
	return append(append(append([]byte{}, data[:loc[0]]...), declaration...), data[loc[1]:]...)
}

// feedZones are the zone names RFC 822 and common feeds use. Go's parser
// would read an unknown name as UTC, so these are replaced with offsets.
// Where an abbreviation is ambiguous the reading feeds use most wins: CST
// is US Central, IST is India.
var feedZones = map[string]string{"UT": "+0000", "UTC": "+0000", "GMT": "+0000", "Z": "+0000", "WET": "+0000",
	"EST": "-0500", "EDT": "-0400", "CST": "-0600", "CDT": "-0500", "MST": "-0700", "MDT": "-0600", "PST": "-0800", "PDT": "-0700",
	"AKST": "-0900", "AKDT": "-0800", "HST": "-1000", "AST": "-0400", "ADT": "-0300", "NST": "-0330", "NDT": "-0230",
	"BRT": "-0300", "ART": "-0300",
	"BST": "+0100", "WEST": "+0100", "CET": "+0100", "MET": "+0100", "MEZ": "+0100", "WAT": "+0100",
	"CEST": "+0200", "MEST": "+0200", "MESZ": "+0200", "EET": "+0200", "SAST": "+0200", "CAT": "+0200",
	"EEST": "+0300", "MSK": "+0300", "TRT": "+0300", "EAT": "+0300", "IRST": "+0330", "GST": "+0400",
	"PKT": "+0500", "IST": "+0530", "NPT": "+0545", "ICT": "+0700", "WIB": "+0700",
	"HKT": "+0800", "SGT": "+0800", "PHT": "+0800", "AWST": "+0800", "WITA": "+0800",
	"JST": "+0900", "KST": "+0900", "WIT": "+0900", "ACST": "+0930", "ACDT": "+1030",
	"AEST": "+1000", "AEDT": "+1100", "NZST": "+1200", "NZDT": "+1300"}

// feedDates are the layouts feedDate tries after removing any weekday and
// replacing a zone name. Day "2" also reads two-digit days, and "Jan" and
// "January" read any capitalization.
var feedDates = []string{
	time.RFC3339Nano, "2006-01-02T15:04:05.999999999-0700", "2006-01-02T15:04Z07:00", "2006-01-02T15:04-0700",
	"2 Jan 2006 15:04:05 -0700", "2 Jan 2006 15:04 -0700", "2 Jan 06 15:04:05 -0700", "2 Jan 06 15:04 -0700",
	"2 Jan 2006 15:04:05 -07:00", "2 Jan 2006 15:04 -07:00",
	"2 January 2006 15:04:05 -0700", "2 January 2006 15:04 -0700", "2 January 2006 15:04:05 -07:00",
	"02-Jan-06 15:04:05 -0700", "02-Jan-2006 15:04:05 -0700",
	"2006-01-02 15:04:05 -0700", "2006-01-02 15:04:05-07:00", "2006-01-02 15:04:05 -07:00", "2006-01-02 15:04 -0700",
	"2006-01-02 15:04:05.999999999 -0700", "2006-01-02 15:04:05.999999999-07:00",
}

// feedLocalDates have no zone at all; feedLocalDays have no time either.
var feedLocalDates = []string{"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999", "2006-01-02T15:04", "2006-01-02 15:04",
	"2 Jan 2006 15:04:05", "2 Jan 2006 15:04", "2 January 2006 15:04:05", "2 January 2006 15:04"}
var feedLocalDays = []string{"2006-01-02"}

// gmtOffset matches a zone written as GMT+1, UTC-05, GMT+0530 or GMT+5:30.
var gmtOffset = regexp.MustCompile(`(?i)^(?:GMT|UTC)([+-])(\d{1,2})(?::?(\d{2}))?$`)

// feedDate reads a feed's publication date in the forms publishers use:
// RFC 822 and 1123 with or without a weekday, one- or two-digit days,
// optional seconds, named zones and colon offsets, RFC 850, and ISO 8601
// with or without an offset. It reports false for anything else, or for
// dates before 1970 or after 9999.
func feedDate(raw string) (time.Time, bool) {
	t, _, ok := feedDateZone(raw)
	return t, ok
}

// feedDateZone is feedDate that also reports whether the date named a zone.
// A date without one is returned as if it were UTC; a date with no time of
// day reports zoned, since no offset can be inferred from it.
func feedDateZone(raw string) (time.Time, bool, bool) {
	raw = strings.Join(strings.Fields(raw), " ")
	if raw == "" || len(raw) > 64 {
		return time.Time{}, false, false
	}
	if comma := strings.IndexByte(raw, ','); comma > 0 && comma <= len("Wednesday") && !strings.ContainsAny(raw[:comma], "0123456789 ") {
		raw = strings.TrimSpace(raw[comma+1:])
	} else if space := strings.IndexByte(raw, ' '); space > 0 && weekdayName(raw[:space]) {
		raw = strings.TrimSpace(raw[space+1:])
	}
	words := strings.Split(raw, " ")
	for i, word := range words {
		if strings.EqualFold(word, "Sept") {
			words[i] = "Sep"
		}
	}
	if last := words[len(words)-1]; len(words) > 1 {
		if offset, ok := feedZones[strings.ToUpper(last)]; ok {
			words[len(words)-1] = offset
		} else if m := gmtOffset.FindStringSubmatch(last); m != nil {
			hours, minutes := m[2], m[3]
			if len(hours) == 1 {
				hours = "0" + hours
			}
			if minutes == "" {
				minutes = "00"
			}
			words[len(words)-1] = m[1] + hours + minutes
		}
	}
	raw = strings.Join(words, " ")
	for _, layout := range feedDates {
		if t, err := time.Parse(layout, raw); err == nil {
			t, ok := sensibleFeedDate(t)
			return t, ok, ok
		}
	}
	for _, layout := range feedLocalDates {
		if t, err := time.ParseInLocation(layout, raw, time.UTC); err == nil {
			t, ok := sensibleFeedDate(t)
			return t, false, ok
		}
	}
	for _, layout := range feedLocalDays {
		if t, err := time.ParseInLocation(layout, raw, time.UTC); err == nil {
			t, ok := sensibleFeedDate(t)
			return t, ok, ok
		}
	}
	return time.Time{}, false, false
}

// weekdayName reports whether s is a weekday name or abbreviation, as some
// feeds write one without the comma.
func weekdayName(s string) bool {
	s = strings.ToLower(strings.TrimSuffix(s, "."))
	for _, day := range []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"} {
		if s == day || s == day[:3] || (len(s) == 4 && strings.HasPrefix(day, s)) {
			return true
		}
	}
	return false
}

func sensibleFeedDate(t time.Time) (time.Time, bool) {
	if t.Year() < 1970 || t.Year() > 9999 {
		return time.Time{}, false
	}
	return t, true
}

// itemLink picks a story's address: feedburner:origLink when the feed is
// relayed through FeedBurner, else the first alternate link (rel compared
// without regard to case), else a permalink guid. It returns the address
// and the xml:base it is relative to.
func itemLink(x xmlEntry, entryBase string) (string, string) {
	for _, orig := range x.OrigLinks {
		if raw := strings.TrimSpace(orig.Text); raw != "" {
			return raw, entryBase
		}
	}
	for _, l := range x.Links {
		if rel := strings.ToLower(strings.TrimSpace(l.Rel)); rel != "alternate" && rel != "" {
			continue
		}
		raw := strings.TrimSpace(l.Href)
		if raw == "" {
			raw = strings.TrimSpace(l.Text)
		}
		if raw != "" {
			return raw, resolveBase(entryBase, l.Base)
		}
	}
	return permalinkGUID(x), entryBase
}

// permalinkGUID returns an RSS guid that is a web address and a permalink,
// which is what isPermaLink means when it is absent or true.
func permalinkGUID(x xmlEntry) string {
	if strings.EqualFold(strings.TrimSpace(x.GUID.PermaLink), "false") {
		return ""
	}
	guid := strings.TrimSpace(x.GUID.Text)
	if lower := strings.ToLower(guid); strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return guid
	}
	return ""
}

// legacyLink is the address Tidings 0.27 and earlier keyed a guid-less
// story on: the first link whose rel was exactly "alternate" or empty, or
// a permalink guid, resolved against the feed address alone.
func legacyLink(x xmlEntry, base string) string {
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
	if raw == "" {
		raw = permalinkGUID(x)
	}
	return resolveLink(raw, base)
}

// resolveLink resolves raw against base and returns it as WebURL writes
// it, or "" when it is not a public web address.
func resolveLink(raw, base string) string {
	u, err := url.Parse(raw)
	if err != nil || raw == "" {
		return ""
	}
	b, err := url.Parse(base)
	if err != nil {
		return ""
	}
	link, err := WebURL(b.ResolveReference(u).String())
	if err != nil {
		return ""
	}
	return link
}

// storyKey hashes the text a story is keyed on.
func storyKey(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// linkKey is the key of a story the feed gives no guid or id for: its
// address without tracking fields or scheme, so a feed that rotates its
// utm_ fields or moves to https keeps each story's key.
func linkKey(cleanLink string) string {
	s := strings.TrimPrefix(cleanLink, "https://")
	s = strings.TrimPrefix(s, "http://")
	return storyKey("link:" + s)
}

// itemKeys returns a story's key, the keys earlier versions stored it
// under, and whether it is keyed on its address. A guid or id that is blank
// once trimmed is treated as missing: a feed whose guids are all
// whitespace would otherwise give every story one key.
func itemKeys(x xmlEntry, cleanLink, oldLink string) (string, []string, bool) {
	var legacy []string
	addLegacy := func(old, key string) {
		if old != "" && old != key {
			legacy = append(legacy, storyKey(old))
		}
	}
	if guid := strings.TrimSpace(x.GUID.Text); guid != "" {
		addLegacy(x.GUID.Text, guid)
		return storyKey(guid), legacy, false
	}
	if id, ok := preferred(x.IDs); ok {
		trimmed := strings.TrimSpace(id.Text)
		addLegacy(id.Text, trimmed)
		return storyKey(trimmed), legacy, false
	}
	key := linkKey(cleanLink)
	if oldLink != "" {
		legacy = append(legacy, storyKey(oldLink))
	}
	return key, legacy, true
}

// itemBody picks a story's body: content:encoded, Atom content, the
// description, the summary, and last a media description such as a YouTube
// video's, kept as paragraphs.
func itemBody(x xmlEntry) string {
	if strings.TrimSpace(x.Encoded) != "" {
		return x.Encoded
	}
	for _, content := range x.Contents {
		if content.URL == "" && coreElement(content.XMLName) && !content.blank() {
			return content.raw()
		}
	}
	for _, item := range x.Descriptions {
		if coreElement(item.XMLName) && !item.blank() {
			return item.Text
		}
	}
	for _, core := range []bool{true, false} {
		for _, item := range x.Summaries {
			if (!core || coreElement(item.XMLName)) && !item.blank() {
				return item.raw()
			}
		}
	}
	for _, list := range [][]xmlText{x.MediaGroup.Descriptions, x.Descriptions} {
		for _, item := range list {
			if item.blank() {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(item.Type), "html") {
				return item.Text
			}
			return textParagraphs(item.Text)
		}
	}
	return ""
}

// itemTitle is the feed's own title element, or an extension's such as
// itunes:title or media:title when that is missing or blank.
func itemTitle(x xmlEntry) string {
	for _, t := range coreFirst(x.Titles) {
		if title := titleText(t, 500); title != "" {
			return title
		}
	}
	return "Untitled story"
}

// itemDate returns the first readable date: published, pubDate, dc:date,
// then updated, the feed's own elements before extensions.
func itemDate(x xmlEntry) (time.Time, bool, bool) {
	for _, list := range [][]xmlText{x.Published, x.PubDate, x.Date, x.Updated} {
		for _, item := range coreFirst(list) {
			if t, zoned, ok := feedDateZone(item.Text); ok {
				return t, zoned, true
			}
		}
	}
	return time.Time{}, false, false
}

func normalizeItem(x xmlEntry, base, feedBase string) (parsedItem, bool) {
	entryBase := resolveBase(feedBase, x.Base)
	raw, linkBase := itemLink(x, entryBase)
	link := resolveLink(raw, linkBase)
	if link == "" {
		return parsedItem{}, false
	}
	clean := CleanArticleURL(link)
	key, legacy, linkKeyed := itemKeys(x, clean, legacyLink(x, base))
	body := stripFeedBoilerplate(itemBody(x))
	// Relative addresses in the body are relative to the story, unless the
	// feed declared an xml:base for them.
	bodyBase := link
	if entryBase != base {
		bodyBase = entryBase
	}
	audio := entryEpisode(x, entryBase)
	stamp, zoned, dated := itemDate(x)
	e := Entry{AudioURL: audio.URL, AudioType: audio.Type, AudioDuration: audio.Duration, Key: key, Title: itemTitle(x), URL: clean,
		BodyHTML: articleHTML(body, bodyBase, func(address string) string { return address }), Body: readerText(body, maxStoryText),
		ImageURL: entryImage(x, body, entryBase), Topics: publisherTopics(x), legacyKeys: legacy, linkKeyed: linkKeyed}
	return parsedItem{entry: e, stamp: stamp, dated: dated, zoneless: dated && !zoned}, true
}

// feedTrailer matches what may follow a boilerplate line at the end of a
// body: closing tags, whitespace and a final full stop.
var feedTrailer = regexp.MustCompile(`(?is)^[\s.]*(?:</(?:p|div|span|em|i|strong|b)>[\s.]*)*$`)
var openParagraph = regexp.MustCompile(`(?is)<p(?:\s[^>]*)?>\s*$`)

// stripFeedBoilerplate removes the lines WordPress and similar systems add
// to the end of every feed body: "The post X appeared first on Y." and a
// trailing "Continue reading" or "Read more" link.
func stripFeedBoilerplate(body string) string {
	for range 3 {
		before := body
		body = stripPostAppeared(body)
		body = stripMoreLink(body)
		if body == before {
			break
		}
	}
	return body
}

func stripPostAppeared(body string) string {
	lower := strings.ToLower(body)
	at := strings.LastIndex(lower, "appeared first on")
	if at < 0 {
		return body
	}
	tail := lower[at+len("appeared first on"):]
	end := strings.Index(tail, "</a>")
	if end >= 0 && end < 300 {
		tail = tail[end+len("</a>"):]
	} else if len(tail) > 200 || strings.Contains(tail, "<") {
		return body
	} else {
		tail = ""
	}
	if !feedTrailer.MatchString(tail) {
		return body
	}
	from := max(0, at-800)
	for search := at; search > from; {
		start := strings.LastIndex(lower[from:search], "the post ")
		if start < 0 {
			return body
		}
		start += from
		search = start
		between := lower[start:at]
		if strings.Contains(between, "<p") || strings.Contains(between, "</p") || strings.Contains(between, "<br") || strings.Contains(between, "<div") {
			return body
		}
		if prefix, ok := lineStart(body[:start]); ok {
			return strings.TrimRight(prefix, " \t\r\n")
		}
	}
	return body
}

// lineBreak matches the end of an element that ends a line.
var lineBreak = regexp.MustCompile(`(?i)(?:</p>|</div>|<br\s*/?>|</h[1-6]>|</li>|</ul>|</ol>|</blockquote>)$`)

// lineStart reports whether text ending in prefix starts a new line or
// sentence there, and returns prefix without an opening paragraph tag that
// would be left empty.
func lineStart(prefix string) (string, bool) {
	if loc := openParagraph.FindStringIndex(prefix); loc != nil {
		return prefix[:loc[0]], true
	}
	trimmed := strings.TrimRight(prefix, " \t\r\n")
	if trimmed == "" || lineBreak.MatchString(trimmed) || strings.HasSuffix(trimmed, "…") {
		return trimmed, true
	}
	if last := trimmed[len(trimmed)-1]; last == '.' || last == '!' || last == '?' || last == ']' {
		return trimmed, true
	}
	return "", false
}

var moreLink = regexp.MustCompile(`(?is)<a\s[^>]*>\s*(?:continue reading|read more)\b(?:[^<]|<(?:span|em|i|strong|b|small)(?:\s[^>]*)?>|</(?:span|em|i|strong|b|small)>)*</a>[\s.]*(?:</(?:p|div)>\s*)*$`)

func stripMoreLink(body string) string {
	loc := moreLink.FindStringIndex(body)
	if loc == nil {
		return body
	}
	prefix := body[:loc[0]]
	if open := openParagraph.FindStringIndex(prefix); open != nil {
		prefix = prefix[:open[0]]
	}
	return strings.TrimRight(prefix, " \t\r\n")
}
