// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Validate the complete selection before any network request or write.
// Directory picks must still be enabled. Website mode uses the same URL
// checks and public-only transport as adding a subscription manually.
func (a *App) selectedSources(r *http.Request, preview bool) ([]Feed, bool, error) {
	form := r.PostForm
	invalid := errors.New("Choose up to six different feeds or websites.")
	if (form.Has("website") && form.Get("website") != "1") || len(form["sites"]) > 1 || len(form["website"]) > 1 || len(form["tags"]) > 1 || form.Has("scope") {
		return nil, false, invalid
	}
	sites := form.Get("website") == "1"
	addresses := form["pick"]
	// A card's own button looks at that source alone, whatever is ticked.
	if form.Has("only") {
		if !preview || len(form["only"]) != 1 || form.Has("sites") {
			return nil, false, invalid
		}
		addresses = form["only"]
	}
	if sites && preview && form.Has("sites") {
		if len(addresses) > 0 {
			return nil, false, invalid
		}
		addresses = strings.Fields(form.Get("sites"))
	} else if form.Has("sites") {
		return nil, false, invalid
	}
	if len(addresses) < 1 || len(addresses) > compareLimit {
		return nil, false, invalid
	}
	var catalog map[string]Suggestion
	if !sites {
		enabled, err := a.Store.CatalogCategories(r.Context())
		if err != nil {
			return nil, false, errors.New("Could not load the directory. Try again later.")
		}
		catalog = map[string]Suggestion{}
		for _, item := range a.Catalog {
			if enabled[item.Category] {
				catalog[item.URL] = item
			}
		}
	}
	tags, err := ParseTags(form.Get("tags"))
	if err != nil {
		return nil, false, err
	}
	var feeds []Feed
	seen := map[string]bool{}
	for i, raw := range addresses {
		if sites && preview && !strings.Contains(raw, "://") {
			raw = "https://" + raw
		}
		address, err := WebURL(raw)
		if err != nil || seen[address] {
			return nil, false, invalid
		}
		seen[address] = true
		source, ok := catalog[address]
		if !sites && !ok {
			return nil, false, invalid
		}
		f := Feed{ID: int64(i), URL: address, Title: source.Title, Tags: tags}
		if len(tags) == 0 {
			f.Category = source.Category
		}
		feeds = append(feeds, f)
	}
	return feeds, sites, nil
}

func (a *App) compareSources(w http.ResponseWriter, r *http.Request) {
	selected, sites, err := a.selectedSources(r, true)
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	existing, err := a.Store.Feeds(r.Context(), current(r).User.ID, false)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	followed := map[string]bool{}
	for _, f := range existing {
		followed[f.URL] = true
	}
	ctx, cancel := context.WithTimeout(r.Context(), interestSearchLimit)
	defer cancel()
	picks := make([]finding, len(selected))
	for i, f := range selected {
		u, _ := url.Parse(f.URL)
		picks[i] = finding{Suggestion: Suggestion{URL: f.URL, Title: f.Title, Category: f.Category}, Host: u.Hostname(), Failed: true}
		if f.Title == "" {
			picks[i].Title = u.Hostname()
		}
	}
	runPublisherQueues(ctx, selected, func(f Feed) {
		select {
		case a.previewSlots <- struct{}{}:
			defer func() { <-a.previewSlots }()
		case <-ctx.Done():
			return
		}
		item := &picks[f.ID]
		if sites {
			result := a.Fetcher.interestFeed(ctx, f.URL)
			if result.URL == "" {
				return
			}
			item.URL, item.Title, item.Headlines, item.Rate = result.URL, result.Title, result.Headlines, result.Rate
		} else {
			result, err := a.Fetcher.Fetch(ctx, f.URL, "", "")
			if err != nil || len(result.Feed.Entries) == 0 {
				return
			}
			item.Rate = livePostingRate(result.Feed.Entries, time.Now())
			item.Headlines = recentHeadlines(result.Feed.Entries, interestPreviewHeadlines)
		}
		item.Failed = false
		item.Following = followed[item.URL] || followed[f.URL]
	})
	v := finderView{Comparing: true, Websites: sites}
	seen := map[string]bool{}
	for _, pick := range picks {
		if !seen[pick.URL] {
			seen[pick.URL] = true
			if !pick.Failed && !pick.Following {
				v.CanFollow = true
			}
			v.Suggestions = append(v.Suggestions, pick)
		}
	}
	a.render(w, r, page{Kind: "finder", Title: "Compare sources", Finder: v}, http.StatusOK)
}

func (a *App) followFindings(w http.ResponseWriter, r *http.Request) {
	selected, _, err := a.selectedSources(r, false)
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	trial := r.PostForm.Has("trial")
	if trial {
		if len(r.PostForm["trial"]) != 1 || r.PostForm.Get("trial") != "1" {
			a.bad(w, r, "Choose whether to try or follow these sources.")
			return
		}
		ends := time.Now().Add(trialLength).Unix()
		for i := range selected {
			selected[i].TrialEnds = ends
		}
	}
	uid := current(r).User.ID
	if err := a.Store.Subscribe(r.Context(), uid, selected, false); err != nil {
		a.problem(w, r, http.StatusBadRequest, "Could not follow these sources. No subscriptions changed.", err)
		return
	}
	a.StartRefresh(uid, false)
	did := "feeds-followed"
	if trial {
		did = "trial-started"
	}
	http.Redirect(w, r, "/sources?notice="+did+"#your-sources", http.StatusSeeOther)
}
