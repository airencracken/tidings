// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"errors"
	"net/http"
)

const maxSavedInterests = 50

const (
	interestProviderHealthy = 1
	interestProviderFailed  = 2
)

var errSavedInterestLimit = errors.New("You can save up to 50 interests")

func (s *Store) savedInterests(ctx context.Context, uid int64) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT phrase FROM saved_interests WHERE user_id=? ORDER BY phrase COLLATE NOCASE, phrase", uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []string
	for rows.Next() {
		var phrase string
		if err := rows.Scan(&phrase); err != nil {
			return nil, err
		}
		found = append(found, phrase)
	}
	return found, rows.Err()
}

func (s *Store) saveInterest(ctx context.Context, uid int64, phrase string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var count int
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT count(*), COALESCE(max(phrase=?),0) FROM saved_interests WHERE user_id=?", phrase, uid).Scan(&count, &exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	if count >= maxSavedInterests {
		return errSavedInterestLimit
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO saved_interests(user_id,phrase) VALUES(?,?)", uid, phrase); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *App) changeSavedInterest(remove bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if scope(r) {
			a.problem(w, r, http.StatusForbidden, "", nil)
			return
		}
		phrase, err := readInterest(r.PostForm["interest"])
		if err != nil {
			a.bad(w, r, err.Error())
			return
		}
		if !remove && interestWords(phrase) == "" {
			a.bad(w, r, "Enter an interest with letters or numbers")
			return
		}
		uid := current(r).User.ID
		if remove {
			_, err = a.Store.DB.ExecContext(r.Context(), "DELETE FROM saved_interests WHERE user_id=? AND phrase=?", uid, phrase)
		} else {
			err = a.Store.saveInterest(r.Context(), uid, phrase)
		}
		if errors.Is(err, errSavedInterestLimit) {
			a.bad(w, r, err.Error())
			return
		}
		if err != nil {
			a.fail(w, r, err)
			return
		}
		target := cmp.Or(readingReturn(r), "/sources#find-sources")
		if r.PostForm.Get("from") == interestView {
			target = "/?view=interests#saved-interests"
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	}
}

func (s *interestProvider) Status() string {
	switch s.health.Load() {
	case interestProviderHealthy:
		return "The provider responded to the last check."
	case interestProviderFailed:
		return "The provider failed the last check. Check the endpoint, API key, or provider settings."
	default:
		return "The provider is configured. Run a test to check it."
	}
}

func (a *App) checkInterestProvider(w http.ResponseWriter, r *http.Request) {
	if !current(r).User.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	if a.interestSearch == nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	provider := a.interestSearch.selectProvider(r.PostForm["provider"])
	if provider == nil {
		a.bad(w, r, "Choose a configured search provider")
		return
	}
	select {
	case a.interestSearch.slots <- struct{}{}:
		defer func() { <-a.interestSearch.slots }()
	default:
		a.problem(w, r, http.StatusServiceUnavailable, "Search is busy. Try again in a moment.", nil)
		return
	}
	_, err := provider.candidates(r.Context(), "RSS feeds")
	provider.recordHealth(err)
	http.Redirect(w, r, "/admin#interest-provider", http.StatusSeeOther)
}

func (s *interestProvider) recordHealth(err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	if err != nil {
		s.health.Store(interestProviderFailed)
	} else {
		s.health.Store(interestProviderHealthy)
	}
}
