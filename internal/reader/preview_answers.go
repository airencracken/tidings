// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build preview

package reader

import (
	_ "embed"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed preview_answers.html
var previewPage string

//go:embed preview_answers.js
var previewScript string

//go:embed preview_answers.css
var previewStyle string

// previewRound is one set of stories to judge.
type previewRound struct {
	Made      int64          `json:"made"`
	Interests []string       `json:"interests"`
	Stories   []PreviewStory `json:"stories"`
}

type previewAnswers struct {
	mu     sync.Mutex
	file   string
	page   *template.Template
	Rounds []previewRound `json:"rounds"`
}

// PreviewAnswers adds the pages for judging stories, kept in one private file.
func (a *App) PreviewAnswers(file string) error {
	p := &previewAnswers{file: file}
	data, err := os.ReadFile(file) //nolint:gosec // The person running the preview names it.
	if err == nil {
		err = json.Unmarshal(data, p)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if p.page, err = template.New("answers").Funcs(template.FuncMap{
		"date": func(at int64) string { return time.Unix(at, 0).Format("January 2") },
		"add":  func(a, b int) int { return a + b },
	}).Parse(previewPage); err != nil {
		return err
	}
	a.mux.HandleFunc("GET /answers", func(w http.ResponseWriter, r *http.Request) { p.show(a, w, r) })
	for path, file := range map[string][2]string{"/answers.js": {"text/javascript", previewScript}, "/answers.css": {"text/css", previewStyle}} {
		a.mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", file[0]+"; charset=utf-8")
			_, _ = w.Write([]byte(file[1]))
		})
	}
	a.mux.HandleFunc("POST /answers", func(w http.ResponseWriter, r *http.Request) { p.answer(a, w, r) })
	a.mux.HandleFunc("POST /answers/new", func(w http.ResponseWriter, r *http.Request) { p.another(a, w, r) })
	a.mux.HandleFunc("POST /answers/interests", func(w http.ResponseWriter, r *http.Request) { p.interests(a, w, r) })
	return nil
}

// keep writes the file whole or not at all.
func (p *previewAnswers) keep(rounds []previewRound) error {
	data, err := json.MarshalIndent(struct {
		Rounds []previewRound `json:"rounds"`
	}{rounds}, "", "  ")
	if err != nil {
		return err
	}
	next, err := os.CreateTemp(filepath.Dir(p.file), ".answers-*") // readable by its owner only
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(next.Name()) }()
	_, err = next.Write(append(data, '\n'))
	if err := errors.Join(err, next.Sync(), next.Close()); err != nil {
		return err
	}
	if err := os.Rename(next.Name(), p.file); err != nil {
		return err
	}
	p.Rounds = rounds
	return nil
}

func (p *previewAnswers) make(a *App, r *http.Request) error {
	now := time.Now()
	judged := map[string]bool{}
	for _, round := range p.Rounds {
		for _, s := range round.Stories {
			if s.About != "" || s.Want != "" {
				judged[s.URL] = true
			}
		}
	}
	interests, stories, err := a.PreviewSet(r.Context(), current(r).User.ID, now, judged)
	if err != nil {
		return err
	}
	return p.keep(append(slices.Clone(p.Rounds), previewRound{now.Unix(), interests, stories}))
}

func (p *previewAnswers) show(a *App, w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	saved, err := a.Store.interestMeanings(r.Context(), current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	v := struct {
		CSRF      string
		Interests []savedInterest
		Round     int
		Stories   []PreviewStory
		Answered  int
		Changed   bool
		Saved     bool
		About     []string
		Want      []string
	}{CSRF: current(r).CSRF, Interests: saved, About: []string{"yes", "partly", "no"}, Want: []string{"yes", "maybe", "no"}, Saved: r.URL.Query().Has("saved")}
	if len(saved) > 0 {
		if len(p.Rounds) == 0 {
			if err := p.make(a, r); err != nil {
				a.fail(w, r, err)
				return
			}
		}
		v.Round = len(p.Rounds) - 1
		round := p.Rounds[v.Round]
		v.Stories = round.Stories
		names := make([]string, len(saved))
		for i, s := range saved {
			if names[i] = s.Phrase; s.About != "" {
				names[i] += " (" + s.About + ")"
			}
		}
		v.Changed = !slices.Equal(names, round.Interests)
		for _, s := range v.Stories {
			if s.About != "" && s.Want != "" {
				v.Answered++
			}
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	_ = p.page.Execute(w, v)
}

func (p *previewAnswers) answer(a *App, w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	round, err := strconv.Atoi(r.PostForm.Get("round"))
	at, err2 := strconv.Atoi(r.PostForm.Get("story"))
	about, want, note := r.PostForm.Get("about"), r.PostForm.Get("want"), strings.TrimSpace(r.PostForm.Get("note"))
	if err != nil || err2 != nil || round < 0 || round >= len(p.Rounds) || at < 0 || at >= len(p.Rounds[round].Stories) ||
		!slices.Contains([]string{"", "yes", "partly", "no"}, about) || !slices.Contains([]string{"", "yes", "maybe", "no"}, want) || len(note) > 2000 {
		a.bad(w, r, "Choose an answer on the page.")
		return
	}
	rounds := slices.Clone(p.Rounds)
	rounds[round].Stories = slices.Clone(rounds[round].Stories)
	s := &rounds[round].Stories[at]
	s.About, s.Want, s.Note = about, want, note
	if err := p.keep(rounds); err != nil {
		a.fail(w, r, err)
		return
	}
	if r.Header.Get("Accept") == "application/json" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/answers?saved=1#story-"+strconv.Itoa(at), http.StatusSeeOther)
}

func (p *previewAnswers) another(a *App, w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.make(a, r); err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/answers", http.StatusSeeOther)
}

// interests saves one interest a line, with what it means after a colon.
func (p *previewAnswers) interests(a *App, w http.ResponseWriter, r *http.Request) {
	uid := current(r).User.ID
	for line := range strings.Lines(r.PostForm.Get("interests")) {
		phrase, about, _ := strings.Cut(line, ":")
		if strings.TrimSpace(phrase) == "" {
			continue
		}
		phrase, err := readInterest([]string{phrase})
		if about = strings.TrimSpace(about); err != nil || interestWords(phrase) == "" || len([]rune(about)) > maxAbout {
			a.bad(w, r, "Write one interest on each line.")
			return
		}
		if err := a.Store.saveInterest(r.Context(), uid, phrase); err != nil {
			a.bad(w, r, err.Error())
			return
		}
		if about != "" {
			if _, err := a.Store.DB.ExecContext(r.Context(), "UPDATE saved_interests SET about=? WHERE user_id=? AND phrase=?", about, uid, phrase); err != nil {
				a.fail(w, r, err)
				return
			}
		}
	}
	http.Redirect(w, r, "/answers", http.StatusSeeOther)
}
