// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
)

type sourceDetail struct {
	Feed
	Following bool
	Household bool
	// FullStories labels a source whose full stories arrive cut short or
	// not at all; see sourceFetchLabel.
	FullStories string
}

const sourceFollowing = `EXISTS(SELECT 1 FROM subscriptions s WHERE s.user_id=viewer.id AND s.feed_id=f.id)`
const sourceHousehold = `EXISTS(SELECT 1 FROM group_feeds h WHERE h.feed_id=f.id)`

// visibleSource leaves out the internal source of saved pages, which would
// otherwise open to everyone who saved one.
const visibleSource = `f.url<>'` + savedPagesURL + `' AND (` + sourceFollowing + ` OR ` + sourceHousehold + ` OR EXISTS(
 SELECT 1 FROM entries e JOIN states st ON st.entry_id=e.id
 WHERE e.feed_id=f.id AND st.user_id=viewer.id AND st.saved=1) OR EXISTS(
 SELECT 1 FROM source_trials t WHERE t.user_id=viewer.id AND t.feed_id=f.id AND t.ended=1))`

func (s *Store) sourceDetails(ctx context.Context, user, id int64, household bool) (sourceDetail, error) {
	var detail sourceDetail
	var tags string
	err := s.DB.QueryRowContext(ctx, `WITH viewer(id) AS (VALUES (?))
SELECT f.id,f.url,f.title,f.checked,f.next_check,f.gone,f.error,`+movedSuggestion+`,`+sourceFollowing+`,`+sourceHousehold+`,f.article_results,
 coalesce((SELECT t.ends FROM source_trials t WHERE t.user_id=viewer.id AND t.feed_id=f.id AND t.ended=0),0),
 CASE WHEN ? THEN (SELECT json_group_array(tag) FROM (
   SELECT tag FROM household_tags t WHERE t.feed_id=f.id ORDER BY t.position,t.tag
 )) ELSE (SELECT json_group_array(tag) FROM (
   SELECT tag FROM subscription_tags t WHERE t.user_id=viewer.id AND t.feed_id=f.id ORDER BY t.position,t.tag
 )) END
FROM feeds f CROSS JOIN viewer WHERE f.id=? AND `+visibleSource, user, household, id).
		Scan(&detail.ID, &detail.URL, &detail.Title, &detail.Checked, &detail.NextCheck, &detail.Gone, &detail.Error, &detail.MovedTo,
			&detail.Following, &detail.Household, &detail.FullStories, &detail.TrialEnds, &tags)
	if err != nil {
		return sourceDetail{}, err
	}
	detail.FullStories = sourceFetchLabel(detail.FullStories)
	return detail, json.Unmarshal([]byte(tags), &detail.Tags)
}

// followSource follows a source the member can already see, or keeps one on
// trial, and reports which.
func (s *Store) followSource(ctx context.Context, user, id int64) (kept bool, err error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	var feed int64
	if err := tx.QueryRowContext(ctx, `WITH viewer(id) AS (VALUES (?))
INSERT INTO subscriptions(user_id,feed_id)
SELECT viewer.id,f.id FROM feeds f CROSS JOIN viewer WHERE f.id=? AND `+visibleSource+`
ON CONFLICT(user_id,feed_id) DO UPDATE SET feed_id=excluded.feed_id RETURNING feed_id`, user, id).Scan(&feed); err != nil {
		return false, err
	}
	if kept, err = keepTrial(ctx, tx, user, feed); err != nil {
		return false, err
	}
	return kept, tx.Commit()
}

func sourceLocation(id int64, household bool, notice string) string {
	q := url.Values{}
	if household {
		q.Set("scope", "household")
	}
	if notice != "" {
		q.Set("notice", notice)
	}
	return (&url.URL{Path: "/source/" + strconv.FormatInt(id, 10), RawQuery: q.Encode()}).String()
}

func (a *App) showSource(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	household := scope(r)
	detail, err := a.Store.sourceDetails(r.Context(), current(r).User.ID, id, household)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && household && !detail.Household) {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	// The check history is for people who follow the source or see it on
	// the household table.
	var checks []sourceCheck
	if detail.Following || detail.Household {
		if checks, err = a.Store.sourceChecks(r.Context(), id); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	var site string
	if detail.Following && !household {
		if site, err = a.Store.siteOf(r.Context(), detail.Feed); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	a.render(w, r, page{
		SourceSite: site,
		Title:      detail.Title, Kind: "source-detail", SourceDetail: detail, GroupScope: household, Notice: notice(r), SourceChecks: checks,
	}, http.StatusOK)
}

func (a *App) followKnownSource(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	uid := current(r).User.ID
	kept, err := a.Store.followSource(r.Context(), uid, id)
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	did := "subscribed"
	if kept {
		did = "kept"
	} else {
		a.StartRefresh(uid, false)
	}
	to := sourceLocation(id, false, did)
	if r.PostForm.Get("from") == "reading" {
		to = backToReading(r, did)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// moveSourceAddress accepts a source's suggested new address: for the
// member's own subscription, or for the household listing when an owner
// sends scope=household.
func (a *App) moveSourceAddress(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	household := scope(r)
	u := current(r).User
	if household && !u.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	switch err := a.Store.moveSource(r.Context(), u, id, household); {
	case errors.Is(err, sql.ErrNoRows):
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	case errors.Is(err, errNoMove):
		a.bad(w, r, err.Error())
		return
	case err != nil:
		a.fail(w, r, err)
		return
	}
	a.StartRefresh(u.ID, false)
	to := "/sources?notice=moved"
	if household {
		to += "&scope=household"
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}
