// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"net/http"
	"net/url"
)

type starter struct {
	Tag, Description string
	Titles           [4]string
}

// Keep the publisher metadata and addresses in one place, catalog.json.
var starters = []starter{
	{"Home lab", "Run your own services, choose hardware and connect it all.", [4]string{"Selfh.st", "ServeTheHome", "Jeff Geerling", "Home Assistant"}},
	{"Photography", "From a lighting setup to the finished photo essay.", [4]string{"Photography Life", "Strobist", "35mmc", "Lenscratch"}},
	{"Software craft", "Debugging, language design and the machinery inside games.", [4]string{"Julia Evans", "matklad", "Scattered Thoughts", "Fabien Sanglard"}},
	{"Listening room", "Find a record, hear how it was made and try the tools.", [4]string{"The Quietus", "Song Exploder", "CDM Create Digital Music", "Bedroom Producers Blog"}},
	{"Weekend projects", "Build with a Pi, explore vintage chips or try solar power.", [4]string{"Raspberry Pi Tutorials", "Ken Shirriff’s blog", "Hackaday", "Low-tech Magazine"}},
	{"Long reads", "Essays and reporting on science, history and culture.", [4]string{"Quanta Magazine", "The Public Domain Review", "Undark", "Noema"}},
}

type starterView struct {
	starter
	Sources   []catalogSource
	Available int
}

func starterViews(catalog []Suggestion, enabled map[string]bool, followed []Feed) []starterView {
	byTitle := map[string]Suggestion{}
	for _, item := range catalog {
		if enabled[item.Category] {
			byTitle[item.Title] = item
		}
	}
	ids := map[string]int64{}
	for _, f := range followed {
		ids[f.URL] = f.ID
	}
	var views []starterView
	for _, set := range starters {
		v := starterView{starter: set}
		for _, title := range set.Titles {
			if item, ok := byTitle[title]; ok {
				v.Sources = append(v.Sources, catalogSource{Suggestion: item, FollowedID: ids[item.URL]})
				if ids[item.URL] == 0 {
					v.Available++
				}
			}
		}
		if len(v.Sources) >= 2 {
			views = append(views, v)
		}
	}
	return views
}

func (a *App) followStarter(w http.ResponseWriter, r *http.Request) {
	u := current(r).User
	group := scope(r)
	if group && !u.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	tags, selected := r.PostForm["starter"], r.PostForm["pick"]
	if len(tags) != 1 || len(selected) < 1 || len(selected) > 4 || len(r.PostForm["scope"]) > 1 {
		a.bad(w, r, "Choose one or more sources from a single collection.")
		return
	}
	enabled, err := a.Store.CatalogCategories(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	allowed := map[string]Feed{}
	for _, set := range starterViews(a.Catalog, enabled, nil) {
		if set.Tag == tags[0] {
			for _, item := range set.Sources {
				allowed[item.Title] = Feed{URL: item.URL, Title: item.Title, Category: set.Tag, Tags: []string{item.Category}}
			}
		}
	}
	var feeds []Feed
	for _, name := range selected {
		f, ok := allowed[name]
		if !ok {
			a.bad(w, r, "This selection has changed. Open the collection and choose again.")
			return
		}
		delete(allowed, name)
		feeds = append(feeds, f)
	}
	if err := a.Store.Subscribe(r.Context(), u.ID, feeds, group); err != nil {
		a.bad(w, r, err.Error())
		return
	}
	a.StartRefresh(u.ID, false)
	q := url.Values{"notice": {"subscribed"}}
	if group {
		q.Set("scope", "household")
	}
	http.Redirect(w, r, "/sources?"+q.Encode()+"#your-sources", http.StatusSeeOther)
}
