package reader

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/airencracken/comfylib/token"
)

const readingPackType = "application/epub+zip"
const readingPackLimit = 30

func (a *App) downloadReadingPack(w http.ResponseWriter, r *http.Request) {
	selected := r.PostForm["story"]
	if len(selected) == 0 || len(selected) > readingPackLimit {
		a.bad(w, r, "Choose between 1 and 30 saved stories.")
		return
	}

	ids := make([]int64, 0, len(selected))
	seen := make(map[int64]bool, len(selected))
	for _, value := range selected {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id < 1 || seen[id] {
			a.bad(w, r, "Choose each saved story once.")
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}

	entries, notes, err := a.Store.readingPackEntries(r.Context(), current(r).User.ID, ids)
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusNotFound, "A selected story is no longer on your saved shelf.", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}

	var book bytes.Buffer
	if err := writeReadingPack(&book, entries, notes, time.Now()); err != nil {
		a.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", readingPackType)
	w.Header().Set("Content-Disposition", `attachment; filename="tidings-reading-pack.epub"`)
	w.Header().Set("Content-Length", strconv.Itoa(book.Len()))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(book.Bytes())
}

// readingPackEntries reads the chosen saved stories and the reader's own
// highlights on them.
func (s *Store) readingPackEntries(ctx context.Context, user int64, ids []int64) ([]Entry, map[int64][]highlight, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	entries := make([]Entry, 0, len(ids))
	notes := map[int64][]highlight{}
	for _, id := range ids {
		entry, err := readEntry(ctx, tx, user, id)
		if err != nil {
			return nil, nil, err
		}
		if !entry.Saved {
			return nil, nil, sql.ErrNoRows
		}
		entries = append(entries, entry)
		rows, err := tx.QueryContext(ctx, `SELECT id,quote,prefix,suffix,note FROM highlights WHERE user_id=? AND entry_id=? ORDER BY id`, user, id)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			h := highlight{EntryID: id}
			if err := rows.Scan(&h.ID, &h.Quote, &h.Prefix, &h.Suffix, &h.Note); err != nil {
				return nil, nil, errors.Join(err, rows.Close())
			}
			notes[id] = append(notes[id], h)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, nil, err
		}
	}
	return entries, notes, tx.Commit()
}

type packSegment struct {
	Text    string
	Mark    bool
	Anchors []int
}

type packNote struct {
	Number int
	Quote  string
	Note   []string
	Found  bool
}

type packChapter struct {
	Number             int
	Title, Source, URL string
	Paragraphs         [][][]packSegment
	FullStory          bool
	Notes              []packNote
}

// packHighlights marks a chapter's highlights in its plain-text paragraphs
// and numbers them for the chapter's notes section.
func packHighlights(paragraphs [][]string, highlights []highlight) ([][][]packSegment, []packNote) {
	var pieces []string
	for _, lines := range paragraphs {
		pieces = append(pieces, lines...)
	}
	var joined strings.Builder
	for _, piece := range pieces {
		joined.WriteString(piece)
	}
	text := []rune(joined.String())
	spans := make([]textSpan, len(highlights))
	notes := make([]packNote, len(highlights))
	for i, h := range highlights {
		spans[i] = locateQuote(text, h.anchor())
		notes[i] = packNote{Number: i + 1, Quote: packText(h.Quote, 8000), Found: spans[i].Found}
		for _, line := range strings.Split(packText(h.Note, 8000), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				notes[i].Note = append(notes[i].Note, line)
			}
		}
	}
	segments := segmentPieces(pieces, spans)
	out := make([][][]packSegment, len(paragraphs))
	next := 0
	for p, lines := range paragraphs {
		for range lines {
			var line []packSegment
			for _, segment := range segments[next] {
				part := packSegment{Text: segment.Text, Mark: len(segment.Marks) > 0}
				for _, start := range segment.Starts {
					part.Anchors = append(part.Anchors, start+1)
				}
				line = append(line, part)
			}
			out[p] = append(out[p], line)
			next++
		}
	}
	return out, notes
}

func packText(value string, limit int) string {
	value = strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\n' && r != '\r' && r != '\t') || r == 0xfffe || r == 0xffff {
			return -1
		}
		return r
	}, value)
	if len(value) > limit {
		value = value[:limit]
	}
	return strings.TrimSpace(strings.ToValidUTF8(value, ""))
}

func packParagraphs(body string) [][]string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	var paragraphs [][]string
	for _, paragraph := range strings.Split(body, "\n\n") {
		if text := strings.TrimSpace(paragraph); text != "" {
			paragraphs = append(paragraphs, strings.Split(text, "\n"))
		}
	}
	return paragraphs
}

func writeReadingPack(dst io.Writer, entries []Entry, highlights map[int64][]highlight, now time.Time) error {
	id, _ := token.New()
	book := struct {
		ID, Modified string
		Chapters     []packChapter
	}{ID: "urn:tidings:reading-pack:" + id, Modified: now.UTC().Format("2006-01-02T15:04:05Z")}

	for i, entry := range entries {
		address, _ := WebURL(entry.URL)
		title := packText(entry.Title, 2048)
		if title == "" {
			title = "Untitled story"
		}
		body := packText(entry.Body, maxStoryText)
		if body == "" {
			body = packText(readerText(entry.BodyHTML, maxStoryText), maxStoryText)
		}
		paragraphs, notes := packHighlights(packParagraphs(body), highlights[entry.ID])
		book.Chapters = append(book.Chapters, packChapter{
			Number: i + 1, Title: title, Source: packText(entry.Source, 2048), URL: address,
			Paragraphs: paragraphs, FullStory: entry.FullStory || entry.SavedPage, Notes: notes,
		})
	}
	z := zip.NewWriter(dst)
	kind, err := z.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
	if err != nil {
		return err
	}
	if _, err := io.WriteString(kind, readingPackType); err != nil {
		return err
	}
	for _, name := range []string{"META-INF/container.xml", "EPUB/package.opf", "EPUB/contents.xhtml"} {
		part, err := z.Create(name)
		if err != nil {
			return err
		}
		if err := readingPackTemplates.ExecuteTemplate(part, name, book); err != nil {
			return err
		}
	}
	for _, chapter := range book.Chapters {
		part, err := z.Create(fmt.Sprintf("EPUB/story-%d.xhtml", chapter.Number))
		if err != nil {
			return err
		}
		if err := readingPackTemplates.ExecuteTemplate(part, "chapter", chapter); err != nil {
			return err
		}
	}
	return z.Close()
}

var readingPackTemplates = template.Must(template.New("reading-pack").Parse(`
{{define "META-INF/container.xml"}}<?xml version="1.0" encoding="UTF-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="EPUB/package.opf" media-type="application/oebps-package+xml"/></rootfiles></container>{{end}}
{{define "EPUB/package.opf"}}<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="book-id">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:identifier id="book-id">{{.ID}}</dc:identifier><dc:title>Tidings reading pack</dc:title><dc:language>en</dc:language><meta property="dcterms:modified">{{.Modified}}</meta></metadata>
<manifest><item id="contents" href="contents.xhtml" media-type="application/xhtml+xml" properties="nav"/>{{range .Chapters}}<item id="story-{{.Number}}" href="story-{{.Number}}.xhtml" media-type="application/xhtml+xml"/>{{end}}</manifest>
<spine>{{range .Chapters}}<itemref idref="story-{{.Number}}"/>{{end}}</spine>
</package>{{end}}
{{define "EPUB/contents.xhtml"}}<?xml version="1.0" encoding="UTF-8"?>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops" xml:lang="en"><head><title>Contents</title></head><body><nav epub:type="toc" id="contents"><h1>Contents</h1><ol>{{range .Chapters}}<li><a href="story-{{.Number}}.xhtml">{{.Title}}</a></li>{{end}}</ol></nav></body></html>{{end}}
{{define "chapter"}}<?xml version="1.0" encoding="UTF-8"?>
<html xmlns="http://www.w3.org/1999/xhtml"><head><title>{{.Title}}</title>{{if .Notes}}<style>mark.highlight { background-color: #fbe8a6; color: inherit; } section.notes { margin-top: 2em; padding-top: 1em; border-top: 1px solid #999; } section.notes blockquote { margin: 0 0 .4em 0; padding-left: .8em; border-left: 3px solid #e2c34d; }</style>{{end}}</head><body>
<h1>{{.Title}}</h1>{{if .Source}}<p>{{.Source}}</p>{{end}}
{{if not .FullStory}}<p>Feed excerpt</p>{{end}}
{{range .Paragraphs}}<p>{{range $line, $segments := .}}{{if $line}}<br/>{{end}}{{range $segments}}{{range .Anchors}}<span id="highlight-{{.}}"></span>{{end}}{{if .Mark}}<mark class="highlight">{{.Text}}</mark>{{else}}{{.Text}}{{end}}{{end}}{{end}}</p>{{else}}<p>This source did not provide any story text.</p>{{end}}
{{if .Notes}}<section class="notes"><h2>Highlights and notes</h2><ol>{{range .Notes}}<li id="note-{{.Number}}"><blockquote>{{if .Found}}<a href="#highlight-{{.Number}}">{{.Quote}}</a>{{else}}{{.Quote}}{{end}}</blockquote>{{if not .Found}}<p><em>Not found in this copy of the story.</em></p>{{end}}{{if .Note}}<p>{{range $i, $line := .Note}}{{if $i}}<br/>{{end}}{{$line}}{{end}}</p>{{end}}</li>{{end}}</ol></section>{{end}}
{{if .URL}}<p><a href="{{.URL}}">Open original story</a></p>{{end}}</body></html>{{end}}
`))
