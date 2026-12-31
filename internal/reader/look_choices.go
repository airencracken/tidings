// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/airencracken/tidings/internal/meaning"
)

const (
	// lessLike asks for less like one story, skipNew leaves out one story from
	// a place the member doesn't follow, and noSource leaves out a source.
	lessLike = "less"
	skipNew  = "skip"
	noSource = "source"

	lookChoicesPath = "/worth-a-look/choices"
	// maxLookChoices is how many of each kind a member can have.
	maxLookChoices = 200
	// skipsKept is how long a skip is kept. The story has left the page long
	// before.
	skipsKept = 60 * 24 * time.Hour

	// A story this close in meaning to one a member wants less of is left out.
	// In 7,609 stories from 800 public feeds, half of them have at most two
	// others this close, and one in ten more than 20.
	tooClose = 0.6
	// Stories from here up to tooClose come lower, by up to lowerBy.
	ratherClose = 0.52
	// lowerBy is about what having an interest in the headline is worth.
	lowerBy = 2.0
	// leftOutMost is the most stories one choice leaves out besides its own,
	// so a few choices can't empty the page.
	leftOutMost = 10
)

// lookProblem is what a member is told when a choice can't be kept.
type lookProblem string

func (p lookProblem) Error() string { return string(p) }

const errLookChoiceLimit = lookProblem("You have 200 choices like this, the most Tidings keeps. Undo one to add another.")

// lookChoice is one thing a member told Worth a look.
type lookChoice struct {
	ID                                        int64
	Kind, Key, Title, Opening, Source, SrcKey string
	Created                                   int64
	// LeftOut and Lower are how many other stories it changed just now.
	LeftOut, Lower int
	sense          meaning.Sense
}

func (s *Store) lookChoices(ctx context.Context, uid int64) ([]lookChoice, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT id,kind,key,title,opening,source,source_key,created FROM look_choices WHERE user_id=? ORDER BY created DESC,id DESC", uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []lookChoice
	for rows.Next() {
		var c lookChoice
		if err := rows.Scan(&c.ID, &c.Kind, &c.Key, &c.Title, &c.Opening, &c.Source, &c.SrcKey, &c.Created); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// keepLookChoice saves a choice, or finds the same one made before.
func (s *Store) keepLookChoice(ctx context.Context, uid int64, c lookChoice, now time.Time) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var id int64
	err = tx.QueryRowContext(ctx, "SELECT id FROM look_choices WHERE user_id=? AND kind=? AND key=?", uid, c.Kind, c.Key).Scan(&id)
	if err == nil || !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM look_choices WHERE user_id=? AND kind='skip' AND created<?", uid, now.Add(-skipsKept).Unix()); err != nil {
		return 0, err
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM look_choices WHERE user_id=? AND kind=?", uid, c.Kind).Scan(&count); err != nil {
		return 0, err
	}
	if count >= maxLookChoices {
		return 0, errLookChoiceLimit
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO look_choices(user_id,kind,key,title,opening,source,source_key,created) VALUES(?,?,?,?,?,?,?,?)",
		uid, c.Kind, c.Key, c.Title, c.Opening, c.Source, c.SrcKey, now.Unix())
	if err != nil {
		return 0, err
	}
	if id, err = result.LastInsertId(); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (s *Store) undoLookChoice(ctx context.Context, uid, id int64) error {
	result, err := s.DB.ExecContext(ctx, "DELETE FROM look_choices WHERE id=? AND user_id=?", id, uid)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return cmp.Or(err, sql.ErrNoRows)
	}
	return nil
}

// applyLookChoices leaves out what a member's choices leave out, lowers what
// is rather close to a story they want less of, and notes in each choice how
// many stories it changed.
func applyLookChoices(stories []lookStory, choices []lookChoice) []lookStory {
	gone, sources := map[string]bool{}, map[string]bool{}
	for _, c := range choices {
		if c.Kind == noSource {
			sources[c.Key] = true
		} else {
			gone[c.Key] = true
		}
	}
	kept := make([]lookStory, 0, len(stories))
	for _, story := range stories {
		if !gone[story.Key] && !sources[story.SourceKey] {
			kept = append(kept, story)
		}
	}
	out := make([]bool, len(kept))
	lower := make([]float64, len(kept))
	for i := range choices {
		c := &choices[i]
		if c.Kind != lessLike {
			continue
		}
		type close struct {
			at   int
			near float64
		}
		var alike []close
		for at := range kept {
			if near := c.sense.Near(kept[at].sense); near >= ratherClose {
				alike = append(alike, close{at, near})
			}
		}
		slices.SortStableFunc(alike, func(a, b close) int { return cmp.Compare(b.near, a.near) })
		for n, story := range alike {
			if story.near >= tooClose && n < leftOutMost {
				out[story.at] = true
				c.LeftOut++
				continue
			}
			lower[story.at] = max(lower[story.at], lowerBy*min(1, (story.near-ratherClose)/(tooClose-ratherClose)))
			c.Lower++
		}
	}
	left := kept[:0]
	for at, story := range kept {
		if !out[at] {
			story.rank -= lower[at]
			left = append(left, story)
		}
	}
	return left
}

// readLookChoice reads a choice from a form. A story from a followed source is
// named by its number, and has to be one the member can see. Any other is one
// the page linked to, which they send back.
func (a *App) readLookChoice(r *http.Request) (lookChoice, error) {
	const invalid = lookProblem("Choose a story on the page.")
	form := r.PostForm
	for _, values := range form {
		if len(values) != 1 {
			return lookChoice{}, invalid
		}
		if len(values[0]) > 2048 || strings.ContainsRune(values[0], 0) {
			return lookChoice{}, lookProblem("One of those is too long.")
		}
	}
	c := lookChoice{Kind: form.Get("kind")}
	if c.Kind != lessLike && c.Kind != skipNew && c.Kind != noSource {
		return c, invalid
	}
	if form.Has("entry") {
		id, err := strconv.ParseInt(form.Get("entry"), 10, 64)
		if err != nil || id < 1 || c.Kind != lessLike {
			return c, invalid
		}
		uid := current(r).User.ID
		var address string
		err = a.Store.DB.QueryRowContext(r.Context(), `SELECT e.title,substr(e.body,1,1000),e.url,f.title,f.url
 FROM entries e JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=? WHERE e.id=? AND `+visible,
			uid, id, uid, uid).Scan(&c.Title, &c.Opening, &address, &c.Source, &c.SrcKey)
		if err != nil {
			return c, err
		}
		c.Key = lookKey(id, address)
	} else {
		var err error
		if c.SrcKey, err = WebURL(form.Get("source_key")); err != nil {
			return c, invalid
		}
		c.Source = plainText(form.Get("source"), 200)
		if c.Kind == noSource {
			c.Key = c.SrcKey
		} else {
			address, err := WebURL(form.Get("url"))
			if err != nil {
				return c, invalid
			}
			c.Key, c.Title = lookKey(0, address), plainText(form.Get("title"), 500)
			// The words are only kept if the directory check read them.
			err = a.Store.DB.QueryRowContext(r.Context(), "SELECT body FROM catalog_profile_stories WHERE url=? AND link=? LIMIT 1", c.SrcKey, address).Scan(&c.Opening)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return c, err
			}
		}
	}
	c.Title, c.Opening, c.Source = truncateRunes(c.Title, 500), truncateRunes(c.Opening, 1000), truncateRunes(c.Source, 200)
	return c, nil
}

// chooseLook serves POST /worth-a-look/choices.
func (a *App) chooseLook(w http.ResponseWriter, r *http.Request) {
	c, err := a.readLookChoice(r)
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	id, err := a.Store.keepLookChoice(r.Context(), current(r).User.ID, c, time.Now())
	if errors.Is(err, errLookChoiceLimit) {
		a.bad(w, r, err.Error())
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, lookPath+"?"+url.Values{"did": {strconv.FormatInt(id, 10)}}.Encode(), http.StatusSeeOther)
}

// undoLook serves POST /worth-a-look/choices/{id}/undo.
func (a *App) undoLook(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	switch err := a.Store.undoLookChoice(r.Context(), current(r).User.ID, id); {
	case errors.Is(err, sql.ErrNoRows):
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	case err != nil:
		a.fail(w, r, err)
		return
	}
	to := lookPath
	if r.PostForm.Get("from") == "choices" {
		to = lookChoicesPath
	}
	http.Redirect(w, r, to+"?notice=look-undone", http.StatusSeeOther)
}

// lookChoicesPage serves GET /worth-a-look/choices, where a member looks over
// and undoes what they told Worth a look.
func (a *App) lookChoicesPage(w http.ResponseWriter, r *http.Request) {
	choices, err := a.Store.lookChoices(r.Context(), current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	a.render(w, r, page{Title: "Your choices for Worth a look", Kind: "look-choices", Notice: notice(r), Look: lookView{Choices: choices}}, http.StatusOK)
}
