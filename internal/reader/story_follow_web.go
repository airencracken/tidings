// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/airencracken/comfylib/navigation"
)

func followingPath(id int64) string {
	return fmt.Sprintf("/following/%d", id)
}

func (a *App) followingIndex(w http.ResponseWriter, r *http.Request) {
	stories, err := a.Store.followings(r.Context(), current(r).User.ID, 0, time.Now())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	follows, err := a.Store.followedNames(r.Context(), current(r).User.ID)
	if err == nil {
		err = a.fillFollowedNames(r.Context(), current(r).User.ID, follows, time.Now())
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.render(w, r, page{Kind: "following", Title: "Following", Following: stories, FollowedNames: follows}, http.StatusOK)
}

func (a *App) followingDetail(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	uid := current(r).User.ID
	stories, err := a.Store.followings(r.Context(), uid, id, time.Now())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if len(stories) == 0 || !stories[0].Available {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	articles, err := a.Store.followedArticles(r.Context(), uid, id)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if len(articles) == 0 {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	a.render(w, r, page{
		Kind: "following-detail", Title: articles[0].Title, Followed: stories[0], FollowedArticles: articles,
	}, http.StatusOK)
}

func (a *App) follow(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	follow, err := a.Store.followStory(r.Context(), current(r).User.ID, id, time.Now())
	switch {
	case errors.Is(err, sql.ErrNoRows):
		a.problem(w, r, http.StatusNotFound, "", nil)
	case errors.Is(err, errStoryFollowLimit):
		a.bad(w, r, "Remove a followed story before adding another. You can keep up to 30.")
	case err != nil:
		a.fail(w, r, err)
	default:
		http.Redirect(w, r, followingPath(follow), http.StatusSeeOther)
	}
}

func (a *App) changeFollowing(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	action := r.PathValue("action")
	var article int64
	if action == "hide" {
		article, err = strconv.ParseInt(r.PostForm.Get("entry"), 10, 64)
		if err != nil || article <= 0 || len(r.PostForm["entry"]) != 1 {
			a.bad(w, r, "Choose an article to hide.")
			return
		}
	}
	err = a.Store.changeFollowedStory(r.Context(), current(r).User.ID, id, article, action, time.Now())
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	target := followingPath(id)
	if action == "remove" {
		target = "/following"
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func followingBack(raw string) *url.URL {
	u := navigation.Local(raw)
	if u == nil || u.RawQuery != "" || u.Fragment != "" {
		return nil
	}
	if segment, ok := strings.CutPrefix(u.Path, "/following/"); ok {
		path := followingPath
		if name, ok := strings.CutPrefix(segment, "names/"); ok {
			segment, path = name, followedNamePath
		}
		id, err := strconv.ParseInt(segment, 10, 64)
		if err == nil && id > 0 && path(id) == u.Path {
			return u
		}
	}
	return nil
}
