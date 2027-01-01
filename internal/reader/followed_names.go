// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/airencracken/tidings/internal/names"
)

const (
	maxFollowedNames       = 50
	maxFollowedNameStories = 100
)

var errNameFollowLimit = errors.New("you can follow up to 50 names, so stop following one first")

type followedName struct {
	ID   int64
	Name string
	// About are the stories about the name, and Mentions those that only
	// mention it, newest first.
	About, Mentions []nameStoryRow
	// Unread is how many stories about it the member has not read.
	Unread int
	// Small are pages of small sites that name it.
	Small []smallPage
	key   string
}

type nameStoryRow struct {
	mention
	Read bool
}

func followedNamePath(id int64) string { return fmt.Sprintf("/following/names/%d", id) }

// followName keeps a name and returns its follow. Following a name again
// changes nothing. A name the member corrected to another follows that one.
func (s *Store) followName(ctx context.Context, uid int64, raw string, now time.Time) (int64, error) {
	name, err := cleanName(raw)
	if err != nil {
		return 0, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	key := names.Key(name)
	var sameKey, sameAs string
	err = tx.QueryRowContext(ctx, `SELECT same_key,same_as FROM name_fixes WHERE user_id=? AND key=? AND same_key<>''`, uid, key).Scan(&sameKey, &sameAs)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if err == nil {
		key, name = sameKey, sameAs
	}
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM followed_names WHERE user_id=? AND key=?`, uid, key).Scan(&id)
	if err == nil || !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM followed_names WHERE user_id=?`, uid).Scan(&count); err != nil {
		return 0, err
	}
	if count >= maxFollowedNames {
		return 0, errNameFollowLimit
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO followed_names(user_id,key,name,created) VALUES(?,?,?,?) RETURNING id`, uid, key, name, now.Unix()).Scan(&id); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// followedNames are the names a member follows, without their stories.
func (s *Store) followedNames(ctx context.Context, uid int64) ([]followedName, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,key,name FROM followed_names WHERE user_id=? ORDER BY name COLLATE NOCASE,id`, uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []followedName
	for rows.Next() {
		var f followedName
		if err := rows.Scan(&f.ID, &f.key, &f.Name); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// fillFollowedNames finds the stories of each followed name.
func (a *App) fillFollowedNames(ctx context.Context, uid int64, follows []followedName, now time.Time) error {
	if len(follows) == 0 {
		return nil
	}
	fixes, err := a.Store.nameFixes(ctx, uid)
	if err != nil {
		return err
	}
	stories, err := a.Store.namedStories(ctx, uid, now)
	if err != nil {
		return err
	}
	byKey := fixesByKey(fixes)
	all, err := a.gatherNames(stories, now, 0, byKey)
	if err != nil {
		return err
	}
	a.nameCache.keepUses(uid, all, now)
	for i := range follows {
		follows[i].fill(stories, all, byKey)
	}
	return nil
}

func (f *followedName) fill(stories []namedStory, all map[string]*newsName, fixes map[string]names.Fix) {
	key := f.key
	if fix, fixed := fixes[key]; fixed && fix.SameAs != "" {
		key = names.Key(fix.SameAs)
	} else if fixed && fix.Kind == names.None {
		// The member said since that it is no name.
		return
	}
	found := nameUnder(all, key)
	for _, story := range stories {
		has, about := false, false
		switch {
		case found != nil:
			has, about = found.stories[story.ID], found.about[story.ID]
		default:
			// Tidings never took these words for a name, but the member
			// says they are, so look for them as written.
			count := countName(story.text, f.Name)
			has = count > 0
			about = count >= aboutName || has && inHeadline(story.Story, f.key)
		}
		row := nameStoryRow{story.mention, story.read}
		switch {
		case about:
			if !row.Read {
				f.Unread++
			}
			if len(f.About) < maxFollowedNameStories {
				f.About = append(f.About, row)
			}
		case has && len(f.Mentions) < maxFollowedNameStories:
			f.Mentions = append(f.Mentions, row)
		}
	}
}

// nameUnder finds a name by its key, or by one that was counted with it.
func nameUnder(all map[string]*newsName, key string) *newsName {
	if n := all[key]; n != nil {
		return n
	}
	for _, n := range all {
		if slices.Contains(n.also, key) {
			return n
		}
	}
	return nil
}

// countName counts name in text as whole words.
func countName(text, name string) int {
	count := 0
	for {
		at := names.Locate(text, name)
		if at < 0 {
			return count
		}
		count++
		text = text[at+len(name):]
	}
}

func (a *App) followNewsName(w http.ResponseWriter, r *http.Request) {
	if len(r.PostForm["name"]) != 1 {
		a.bad(w, r, errNameLength.Error())
		return
	}
	id, err := a.Store.followName(r.Context(), current(r).User.ID, r.PostForm.Get("name"), time.Now())
	switch {
	case errors.Is(err, errNameLength), errors.Is(err, errNameFollowLimit):
		a.bad(w, r, err.Error())
	case err != nil:
		a.fail(w, r, err)
	default:
		http.Redirect(w, r, followedNamePath(id), http.StatusSeeOther)
	}
}

func (a *App) followedNamePage(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	uid := current(r).User.ID
	follows, err := a.Store.followedNames(r.Context(), uid)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	follows = slices.DeleteFunc(follows, func(f followedName) bool { return f.ID != id })
	if len(follows) == 0 {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	if err := a.fillFollowedNames(r.Context(), uid, follows, time.Now()); err != nil {
		a.fail(w, r, err)
		return
	}
	small, err := a.memberSmallPages(r.Context(), uid, time.Now())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	follows[0].Small = pagesNaming(small, follows[0].Name)
	w.Header().Set("Cache-Control", "private, no-store")
	a.render(w, r, page{Kind: "followed-name", Title: follows[0].Name, FollowedNames: follows}, http.StatusOK)
}

func (a *App) unfollowName(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	result, err := a.Store.DB.ExecContext(r.Context(), `DELETE FROM followed_names WHERE id=? AND user_id=?`, id, current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	http.Redirect(w, r, "/following", http.StatusSeeOther)
}

// followKeys are the followed names by key, to mark them on other pages.
func (s *Store) followKeys(ctx context.Context, uid int64) (map[string]int64, error) {
	follows, err := s.followedNames(ctx, uid)
	out := make(map[string]int64, len(follows))
	for _, f := range follows {
		out[f.key] = f.ID
	}
	return out, err
}

// followOf is the follow that covers a name, or 0.
func followOf(follows map[string]int64, n *newsName) int64 {
	id := follows[n.key]
	for _, key := range n.also {
		id = cmp.Or(id, follows[key])
	}
	return id
}
