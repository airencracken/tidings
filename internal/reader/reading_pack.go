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

	entries, err := a.Store.readingPackEntries(r.Context(), current(r).User.ID, ids)
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusNotFound, "A selected story is no longer on your saved shelf.", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}

	var book bytes.Buffer
	if err := writeReadingPack(&book, entries, time.Now()); err != nil {
		a.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", readingPackType)
	w.Header().Set("Content-Disposition", `attachment; filename="tidings-reading-pack.epub"`)
	w.Header().Set("Content-Length", strconv.Itoa(book.Len()))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(book.Bytes())
}

func (s *Store) readingPackEntries(ctx context.Context, user int64, ids []int64) ([]Entry, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	entries := make([]Entry, 0, len(ids))
	for _, id := range ids {
		entry, err := readEntry(ctx, tx, user, id)
		if err != nil {
			return nil, err
		}
		if !entry.Saved {
			return nil, sql.ErrNoRows
		}
		entries = append(entries, entry)
	}
	return entries, tx.Commit()
}

type packChapter struct {
	Number             int
	Title, Source, URL string
	Paragraphs         [][]string
	FullStory          bool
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

func writeReadingPack(dst io.Writer, entries []Entry, now time.Time) error {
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
		body := packText(entry.Body, 64000)
		if body == "" {
			body = packText(readerText(entry.BodyHTML, 64000), 64000)
		}
		book.Chapters = append(book.Chapters, packChapter{
			Number: i + 1, Title: title, Source: packText(entry.Source, 2048), URL: address,
			Paragraphs: packParagraphs(body), FullStory: entry.FullStory,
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
<html xmlns="http://www.w3.org/1999/xhtml"><head><title>{{.Title}}</title></head><body>
<h1>{{.Title}}</h1>{{if .Source}}<p>{{.Source}}</p>{{end}}
{{if not .FullStory}}<p>Feed excerpt</p>{{end}}
{{range .Paragraphs}}<p>{{range $line, $text := .}}{{if $line}}<br/>{{end}}{{$text}}{{end}}</p>{{else}}<p>This source did not provide any story text.</p>{{end}}
{{if .URL}}<p><a href="{{.URL}}">Open original story</a></p>{{end}}</body></html>{{end}}
`))
