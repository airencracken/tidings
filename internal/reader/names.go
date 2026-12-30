// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hash/maphash"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/airencracken/tidings/internal/names"
)

const (
	// nameDays is how far back names are counted, to see which are new.
	nameDays       = 30
	maxNameStories = 3000
	maxNamesShown  = 40
	maxStoryNames  = 14
	maxNamesReview = 20
	maxNameFixes   = 2000
	maxMissedNames = 200
	maxNameLength  = 100
	nameSentence   = 400
)

var (
	errNameFix      = errors.New("choose one name and what it is")
	errNameLength   = errors.New("enter a name of up to 100 characters on one line")
	errNameMissing  = errors.New("those words are not in this story, so copy them exactly as written")
	errNameSame     = errors.New("enter a different name for “Same as”")
	errNameFixLimit = errors.New("you have made as many corrections as Tidings keeps, so undo some first")
)

// nameKinds are the kinds in forms, addresses and downloads, by names.Kind.
var nameKinds = []string{"none", "person", "organization", "place", "thing"}

type namesView struct {
	Days, Kind, Order string
	Scanned           int
	// Short is set when there is too little history to see what is new.
	Short   bool
	Results []newsName
	Unsure  []newsName
	Fixes   []nameFix
	Known   []string
}

type newsName struct {
	Name, Kind          string
	Publishers, Stories int
	// Usual is how many stories a period of this length usually has.
	Usual      int
	Interest   bool
	Hidden     bool
	Sources    []mention
	Entry      int64
	Sentence   string
	key        string
	score      float64
	chances    names.Chances
	uses       []names.Chances
	publishers map[string]bool
	older      int
	text       string
	start, end int
}

type nameFix struct {
	ID                     int64
	Name, Kind, SameAs     string
	Before, Marked, After  string
	key, sameKey, sentence string
	kind                   names.Kind
	missed                 bool
	start, stop            int
}

// nameCache keeps what the net found in each story, before any member's
// corrections, so that a page is only slow to make once.
type nameCache struct {
	mu      sync.Mutex
	running sync.Mutex
	seed    maphash.Seed
	found   map[int64]cachedNames
	// uses is what each member's recent stories together say about a name.
	uses map[int64]recentUses
}

// recentUses may only be read once stored.
type recentUses struct {
	made time.Time
	uses map[string][]names.Chances
}

// usesAge is how old recentUses may grow before a story page asks for new.
const usesAge = 30 * time.Minute

func (c *nameCache) keepUses(uid int64, all map[string]*newsName, now time.Time) {
	kept := recentUses{now, make(map[string][]names.Chances, len(all))}
	for key, n := range all {
		kept.uses[key] = n.uses[:len(n.uses):len(n.uses)]
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.uses == nil || len(c.uses) > 1000 {
		c.uses = map[int64]recentUses{}
	}
	c.uses[uid] = kept
}

// recentNames is what the member's other stories say about names. When that
// is missing or old, it is worked out in the background for the next story.
func (a *App) recentNames(uid int64, now time.Time) map[string][]names.Chances {
	c := &a.nameCache
	c.mu.Lock()
	kept, ok := c.uses[uid]
	c.mu.Unlock()
	if (!ok || now.Sub(kept.made) > usesAge) && a.ctx.Err() == nil && c.running.TryLock() {
		a.wg.Go(func() {
			defer c.running.Unlock()
			if err := a.readRecentNames(a.ctx, uid, now); err != nil && a.ctx.Err() == nil {
				slog.Warn("could not read recent names", "error", err)
			}
		})
	}
	return kept.uses
}

func (a *App) readRecentNames(ctx context.Context, uid int64, now time.Time) error {
	fixes, err := a.Store.nameFixes(ctx, uid)
	if err != nil {
		return err
	}
	stories, err := a.Store.namedStories(ctx, uid, now)
	if err != nil {
		return err
	}
	all, err := a.gatherNames(stories, 0, fixesByKey(fixes))
	if err != nil {
		return err
	}
	a.nameCache.keepUses(uid, all, now)
	return nil
}

type cachedNames struct {
	sum   uint64
	found []names.Found
}

func (c *nameCache) read(net *names.Net, id int64, text string) []names.Found {
	c.mu.Lock()
	if c.found == nil || len(c.found) > 4*maxNameStories {
		c.seed, c.found = maphash.MakeSeed(), map[int64]cachedNames{}
	}
	sum := maphash.String(c.seed, text)
	kept, ok := c.found[id]
	c.mu.Unlock()
	if ok && kept.sum == sum {
		return kept.found
	}
	found := net.InStory(text)
	c.mu.Lock()
	c.found[id] = cachedNames{sum, found}
	c.mu.Unlock()
	return found
}

func (s *Store) nameFixes(ctx context.Context, uid int64) ([]nameFix, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,key,name,kind,same_key,same_as,missed,sentence,start,stop FROM name_fixes WHERE user_id=? ORDER BY id DESC`, uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []nameFix
	for rows.Next() {
		var f nameFix
		if err := rows.Scan(&f.ID, &f.key, &f.Name, &f.kind, &f.sameKey, &f.SameAs, &f.missed, &f.sentence, &f.start, &f.stop); err != nil {
			return nil, err
		}
		f.Kind = nameKinds[f.kind]
		if f.stop > f.start && f.stop <= len(f.sentence) {
			f.Before, f.Marked, f.After = f.sentence[:f.start], f.sentence[f.start:f.stop], f.sentence[f.stop:]
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func fixesByKey(all []nameFix) map[string]names.Fix {
	out := make(map[string]names.Fix, len(all))
	for _, f := range all {
		out[f.key] = names.Fix{Name: f.Name, Kind: f.kind, SameAs: f.SameAs, Missed: f.missed}
	}
	return out
}

type namedStory struct {
	mention
	text, domain string
}

// namedStories are the member's recent stories, under the same visibility,
// skip, source and mute rules as All stories. The one database connection is
// free again before any story is read for names.
func (s *Store) namedStories(ctx context.Context, uid int64, now time.Time) ([]namedStory, error) {
	where, args := entryWhere(uid, Filter{View: "all", Since: now.AddDate(0, 0, -nameDays).Unix(), Until: now.Unix() + 1})
	rows, err := s.DB.QueryContext(ctx, `SELECT e.id,e.title,e.published,substr(e.body,1,12000),f.title,f.url
 FROM entries e JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
 WHERE `+where+` ORDER BY e.published DESC,e.id DESC LIMIT ?`, append(append([]any{uid}, args...), maxNameStories)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []namedStory
	for rows.Next() {
		var n namedStory
		var body, feed string
		if err := rows.Scan(&n.ID, &n.Story, &n.Published, &body, &n.Publisher, &feed); err != nil {
			return nil, err
		}
		n.text, n.domain = names.StoryText(n.Story, body), hostDomain(feed)
		out = append(out, n)
	}
	return out, rows.Err()
}

// gatherNames counts every name in the stories, newest first. Stories from
// before since only say how common a name usually is.
func (a *App) gatherNames(stories []namedStory, since int64, fixes map[string]names.Fix) (map[string]*newsName, error) {
	net, err := names.Default()
	if err != nil {
		return nil, err
	}
	all := map[string]*newsName{}
	for _, story := range stories {
		for _, f := range names.Settle(a.nameCache.read(net, story.ID, story.text), story.text, fixes) {
			n := all[f.Key]
			if n == nil {
				n = &newsName{Name: f.Name, key: f.Key, publishers: map[string]bool{}}
				all[f.Key] = n
			}
			n.uses = append(n.uses, f.Uses...)
			if story.Published < since {
				n.older++
				continue
			}
			n.Stories++
			if n.Entry == 0 {
				n.Entry, n.text, n.start, n.end = story.ID, story.text, f.Start, f.End
			}
			if !n.publishers[story.domain] {
				n.publishers[story.domain] = true
				n.Publishers++
				if len(n.Sources) < 3 {
					n.Sources = append(n.Sources, story.mention)
				}
			}
		}
	}
	joinReversed(all, fixes)
	return all, nil
}

// joinReversed counts Takaichi Sanae with Sanae Takaichi, under whichever
// more stories use.
func joinReversed(all map[string]*newsName, fixes map[string]names.Fix) {
	for key, n := range all {
		first, last, ok := strings.Cut(key, " ")
		other := all[last+" "+first]
		if !ok || strings.Contains(last, " ") || other == nil || other == n {
			continue
		}
		_, fixed := fixes[key]
		if fixed || cmp.Or(cmp.Compare(n.Stories, other.Stories), cmp.Compare(n.older, other.older), cmp.Compare(other.key, key)) > 0 {
			continue
		}
		other.uses = append(other.uses, n.uses...)
		other.Stories += n.Stories
		other.older += n.older
		if other.Entry == 0 {
			other.Entry, other.text, other.start, other.end = n.Entry, n.text, n.start, n.end
		}
		for domain := range n.publishers {
			other.publishers[domain] = true
		}
		for _, m := range n.Sources {
			if len(other.Sources) < 3 && !slices.ContainsFunc(other.Sources, func(o mention) bool { return o.Publisher == m.Publisher }) {
				other.Sources = append(other.Sources, m)
			}
		}
		other.Publishers = len(other.publishers)
		delete(all, key)
	}
}

func (a *App) newsNames(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	for k, v := range q {
		if len(v) != 1 || !slices.Contains([]string{"days", "kind", "order", "notice"}, k) {
			a.bad(w, r, "Choose each filter once.")
			return
		}
	}
	v := namesView{Days: cmp.Or(q.Get("days"), "7"), Kind: q.Get("kind"), Order: cmp.Or(q.Get("order"), "new")}
	days := map[string]int{"1": 1, "7": 7}[v.Days]
	if err != nil || days == 0 || v.Kind != "" && slices.Index(nameKinds, v.Kind) < 1 || v.Order != "new" && v.Order != "most" {
		a.bad(w, r, "Choose a valid name filter.")
		return
	}
	uid, now := current(r).User.ID, time.Now()
	fixes, err := a.Store.nameFixes(r.Context(), uid)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	stories, err := a.Store.namedStories(r.Context(), uid, now)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	interests, err := a.Store.savedInterests(r.Context(), uid)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	since, before := now.AddDate(0, 0, -days).Unix(), 0.0
	for _, story := range stories {
		if story.Published >= since {
			v.Scanned++
		}
	}
	if len(stories) > 0 {
		before = float64(since-stories[len(stories)-1].Published) / 86400
	}
	v.Short = before < float64(days)
	byKey := fixesByKey(fixes)
	all, err := a.gatherNames(stories, since, byKey)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.nameCache.keepUses(uid, all, now)
	for _, n := range all {
		kind, show := names.Decide(n.key, n.uses, byKey)
		if !show || n.Publishers < 2 || v.Kind != "" && v.Kind != nameKinds[kind] {
			continue
		}
		if kind != names.None {
			n.Kind = nameKinds[kind]
		}
		if !v.Short {
			usual := float64(n.older) * float64(days) / before
			n.Usual = int(math.Round(usual))
			n.score = (float64(n.Stories) - usual) / math.Sqrt(usual+1) * math.Log1p(float64(n.Publishers))
		}
		if v.Order == "most" {
			n.score = 0
		}
		n.Interest = slices.ContainsFunc(interests, func(phrase string) bool { return strings.EqualFold(phrase, n.Name) })
		v.Results = append(v.Results, *n)
	}
	slices.SortFunc(v.Results, func(a, b newsName) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(b.Publishers, a.Publishers), cmp.Compare(b.Stories, a.Stories), cmp.Compare(a.key, b.key))
	})
	v.Results = v.Results[:min(maxNamesShown, len(v.Results))]
	w.Header().Set("Cache-Control", "private, no-store")
	a.render(w, r, page{Kind: "names", Title: "Who’s in the news", Names: v, Notice: nameNotice(r)}, http.StatusOK)
}

// nameForm is what the correction form needs beside the page's own data.
type nameForm struct {
	newsName
	CSRF, ReturnTo string
}

func newNameForm(csrf, returnTo string, n newsName) nameForm { return nameForm{n, csrf, returnTo} }

func nameNotice(r *http.Request) string {
	switch r.URL.Query().Get("notice") {
	case "fixed":
		return "Saved. Your correction applies to every story."
	case "undone":
		return "Correction undone."
	}
	return ""
}

// reviewNames shows the names Tidings is least sure of, and every correction
// the member has made.
func (a *App) reviewNames(w http.ResponseWriter, r *http.Request) {
	uid, now := current(r).User.ID, time.Now()
	fixes, err := a.Store.nameFixes(r.Context(), uid)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	stories, err := a.Store.namedStories(r.Context(), uid, now)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	byKey := fixesByKey(fixes)
	all, err := a.gatherNames(stories, now.AddDate(0, 0, -7).Unix(), byKey)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	v := namesView{Fixes: fixes}
	for _, n := range all {
		if _, fixed := byKey[n.key]; fixed || n.Stories < 2 || len(n.uses) == 0 {
			continue
		}
		n.chances = names.Together(n.uses)
		kind, show := names.Decide(n.key, n.uses, nil)
		if show && kind != names.None && n.chances[names.None] < .35 || !show && n.chances[names.None] > .75 || !show && n.chances[names.None] < .35 {
			continue
		}
		n.Hidden = !show
		if kind != names.None {
			n.Kind = nameKinds[kind]
		}
		n.Sentence, _, _ = names.Around(n.text, n.start, n.end, nameSentence)
		v.Unsure = append(v.Unsure, *n)
	}
	slices.SortFunc(v.Unsure, func(a, b newsName) int {
		return cmp.Or(cmp.Compare(b.Stories, a.Stories), cmp.Compare(a.key, b.key))
	})
	v.Unsure = v.Unsure[:min(maxNamesReview, len(v.Unsure))]
	w.Header().Set("Cache-Control", "private, no-store")
	a.render(w, r, page{Kind: "names-review", Title: "Review names", Names: v, Notice: nameNotice(r)}, http.StatusOK)
}

// storyNames are the names in one story, those it uses most first.
func (a *App) storyNames(r *http.Request, e Entry) ([]newsName, error) {
	net, err := names.Default()
	if err != nil {
		return nil, err
	}
	fixes, err := a.Store.nameFixes(r.Context(), current(r).User.ID)
	if err != nil {
		return nil, err
	}
	byKey, text := fixesByKey(fixes), names.StoryText(e.Title, e.Body)
	recent := a.recentNames(current(r).User.ID, time.Now())
	var out []newsName
	for _, f := range names.Settle(net.InStory(text), text, byKey) {
		uses := f.Uses
		if more := recent[f.Key]; len(more) > len(uses) {
			uses = more
		}
		kind, show := names.Decide(f.Key, uses, byKey)
		if !show {
			continue
		}
		n := newsName{Name: f.Name, Entry: e.ID, Stories: len(f.Uses), start: f.Start}
		if kind != names.None {
			n.Kind = nameKinds[kind]
		}
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b newsName) int {
		return cmp.Or(cmp.Compare(b.Stories, a.Stories), cmp.Compare(a.start, b.start))
	})
	return out[:min(maxStoryNames, len(out))], nil
}

func cleanName(raw string) (string, error) {
	name := strings.Join(strings.Fields(raw), " ")
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxNameLength || strings.ContainsFunc(raw, unicode.IsControl) ||
		!strings.ContainsFunc(name, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
		return "", errNameLength
	}
	return name, nil
}

// saveNameFix keeps what a member says about a name in a story they can read.
func (s *Store) saveNameFix(ctx context.Context, uid, entry int64, rawName, kind, rawSame string, now time.Time) error {
	name, err := cleanName(rawName)
	if err != nil {
		return err
	}
	f := nameFix{Name: name, key: names.Key(name)}
	if kind == "same" {
		if f.SameAs, err = cleanName(rawSame); err != nil {
			return err
		}
	} else if i := slices.Index(nameKinds, kind); i >= 0 && rawSame == "" {
		f.kind = names.Kind(i)
	} else {
		return errNameFix
	}
	e, err := s.Entry(ctx, uid, entry)
	if err != nil {
		return err
	}
	net, err := names.Default()
	if err != nil {
		return err
	}
	fixes, err := s.nameFixes(ctx, uid)
	if err != nil {
		return err
	}
	text := names.StoryText(e.Title, e.Body)
	found := net.InStory(text)
	is := func(n names.Found) bool { return n.Key == f.key }
	f.missed = !slices.ContainsFunc(found, is)
	whole, at := e.Title+"\n"+e.Body, 0
	if at = names.Locate(whole, name); at >= 0 {
		f.sentence, f.start, f.stop = names.Around(whole, at, at+len(name), nameSentence)
	} else if !slices.ContainsFunc(names.Settle(found, text, fixesByKey(fixes)), is) {
		return errNameMissing
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if f.SameAs != "" {
		if f.sameKey = names.Key(f.SameAs); f.sameKey == f.key {
			return errNameSame
		}
		// Follow a name that already stands for another one, so that a
		// correction never points at a second correction.
		var key, as string
		err := tx.QueryRowContext(ctx, `SELECT same_key,same_as FROM name_fixes WHERE user_id=? AND key=? AND same_key<>''`, uid, f.sameKey).Scan(&key, &as)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			f.sameKey, f.SameAs = key, as
		}
		if f.sameKey == f.key {
			return errNameSame
		}
		if _, err := tx.ExecContext(ctx, `UPDATE name_fixes SET same_key=?,same_as=? WHERE user_id=? AND same_key=? AND key<>?`, f.sameKey, f.SameAs, uid, f.key, f.sameKey); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO name_fixes(user_id,key,name,kind,same_key,same_as,missed,sentence,start,stop,created) VALUES(?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(user_id,key) DO UPDATE SET name=excluded.name,kind=excluded.kind,same_key=excluded.same_key,same_as=excluded.same_as,missed=excluded.missed,sentence=excluded.sentence,start=excluded.start,stop=excluded.stop,created=excluded.created`,
		uid, f.key, f.Name, f.kind, f.sameKey, f.SameAs, f.missed, f.sentence, f.start, f.stop, now.Unix()); err != nil {
		return err
	}
	var total, missed int
	if err := tx.QueryRowContext(ctx, `SELECT count(*),coalesce(sum(missed),0) FROM name_fixes WHERE user_id=?`, uid).Scan(&total, &missed); err != nil {
		return err
	}
	if total > maxNameFixes || f.missed && missed > maxMissedNames {
		return errNameFixLimit
	}
	return tx.Commit()
}

func (a *App) fixName(w http.ResponseWriter, r *http.Request) {
	for _, field := range []string{"entry", "name", "kind"} {
		if len(r.PostForm[field]) != 1 {
			a.bad(w, r, errNameFix.Error())
			return
		}
	}
	entry, err := strconv.ParseInt(r.PostForm.Get("entry"), 10, 64)
	if err != nil || entry < 1 || len(r.PostForm["same_as"]) > 1 {
		a.bad(w, r, errNameFix.Error())
		return
	}
	kind, same := r.PostForm.Get("kind"), strings.TrimSpace(r.PostForm.Get("same_as"))
	if same != "" {
		// Someone who fills in the other name means it.
		kind = "same"
	}
	err = a.Store.saveNameFix(r.Context(), current(r).User.ID, entry, r.PostForm.Get("name"), kind, same, time.Now())
	switch {
	case errors.Is(err, sql.ErrNoRows):
		a.problem(w, r, http.StatusNotFound, "", nil)
	case slices.Contains([]error{errNameFix, errNameLength, errNameMissing, errNameSame, errNameFixLimit}, err):
		a.bad(w, r, err.Error())
	case err != nil:
		a.fail(w, r, err)
	default:
		target, _ := url.Parse(back(r))
		if target == nil || !strings.HasPrefix(target.Path, "/names") && !strings.HasPrefix(target.Path, "/story/") {
			target = &url.URL{Path: "/names"}
		}
		if strings.HasPrefix(target.Path, "/names") {
			q := target.Query()
			q.Set("notice", "fixed")
			target.RawQuery, target.Fragment = q.Encode(), ""
		} else {
			target.Fragment = "names"
		}
		http.Redirect(w, r, target.String(), http.StatusSeeOther)
	}
}

func (a *App) removeNameFix(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	result, err := a.Store.DB.ExecContext(r.Context(), `DELETE FROM name_fixes WHERE id=? AND user_id=?`, id, current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	http.Redirect(w, r, "/names/review?notice=undone", http.StatusSeeOther)
}

// downloadNameFixes writes one correction a line, as scripts/names reads
// them. The member decides whether anyone else sees the file.
func (a *App) downloadNameFixes(w http.ResponseWriter, r *http.Request) {
	fixes, err := a.Store.nameFixes(r.Context(), current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="tidings-names.jsonl"`)
	w.Header().Set("Cache-Control", "private, no-store")
	out := json.NewEncoder(w)
	out.SetEscapeHTML(false)
	for _, f := range slices.Backward(fixes) {
		row := struct {
			Name     string `json:"name"`
			Kind     string `json:"kind"`
			SameAs   string `json:"same_as,omitempty"`
			Missed   bool   `json:"missed,omitempty"`
			Sentence string `json:"sentence"`
			Start    int    `json:"start"`
			End      int    `json:"end"`
		}{f.Name, f.Kind, f.SameAs, f.missed, f.sentence, f.start, f.stop}
		if f.SameAs != "" {
			row.Kind = "same"
		}
		if err := out.Encode(row); err != nil {
			return
		}
	}
}
