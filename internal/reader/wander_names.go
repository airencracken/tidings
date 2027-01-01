// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/airencracken/tidings/internal/names"
)

// smallPagesShown is how many small sites a name leads to.
const smallPagesShown = 3

// smallPage is a page of a small site, with the site it is on.
type smallPage struct {
	webStory
	Site *webSite
}

// smallPages are the pages of small sites a member could be shown today:
// not of sites they follow, whose stories they have, or turned down, and
// not what they muted. Their order changes daily, so no site is always first.
func (w *smallWeb) smallPages(uid int64, day string, r webReader) []smallPage {
	var sites []*webSite
	for _, s := range w.sites {
		if s.Small && !r.follows[s.Feed] && !r.turnedDown(s) {
			sites = append(sites, s)
		}
	}
	slices.SortFunc(sites, func(a, b *webSite) int {
		return cmp.Compare(wanderHash(uid, day, a.Site), wanderHash(uid, day, b.Site))
	})
	var pages []smallPage
	for _, s := range sites {
		for _, story := range s.Stories {
			if !r.muted(lookStory{Entry: Entry{Title: story.Title, URL: story.URL}}) {
				pages = append(pages, smallPage{story, s})
			}
		}
	}
	return pages
}

// pagesNaming are the first pages with the name in their title, written the
// same way, one of each site.
func pagesNaming(pages []smallPage, name string) []smallPage {
	var found []smallPage
	for _, p := range pages {
		if len(found) > 0 && found[len(found)-1].Site == p.Site || names.Locate(p.Title, name) < 0 {
			continue
		}
		if found = append(found, p); len(found) == smallPagesShown {
			break
		}
	}
	return found
}

func (a *App) memberSmallPages(ctx context.Context, uid int64, now time.Time) ([]smallPage, error) {
	web, err := a.memberWeb(ctx, uid, now)
	if err != nil {
		return nil, err
	}
	r, _, err := a.Store.webChoices(ctx, uid)
	if err != nil {
		return nil, err
	}
	return web.smallPages(uid, now.UTC().Format(time.DateOnly), r), nil
}
