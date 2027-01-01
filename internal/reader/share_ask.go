// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/airencracken/comfylib/join"
	"github.com/airencracken/comfylib/sharelink"
)

// A share link can let whoever opens it ask to join. The member who makes
// the link chooses that, the owner must be taking requests, and an owner
// still answers each one: the link itself lets nobody in. The request stores
// only the link's id, and the owners' queue looks up whose link it was.

// shareAsk is the line at the foot of a shared story, or nothing when the
// link's maker did not choose it or the owner takes no requests.
func (a *App) shareAsk(ctx context.Context, link sharelink.Link, token string) (sharelink.Ask, error) {
	if !link.Asks() {
		return sharelink.Ask{}, nil
	}
	open, err := a.requests.Open(ctx)
	if err != nil || !open {
		return sharelink.Ask{}, err
	}
	return sharelink.Ask{Text: "Want to read here too?", URL: joinPrefix + "?" + url.Values{join.FieldLink: {token}}.Encode()}, nil
}

// shareLinkSource looks up the share link somebody asking to join came from.
// A link that no longer works, or never let people ask, counts for nothing.
func (a *App) shareLinkSource(ctx context.Context, token string) (join.Source, error) {
	link, err := a.links.Resolve(ctx, token)
	if errors.Is(err, sharelink.ErrUnavailable) || err == nil && !link.Asks() {
		return join.Source{}, join.ErrNotFound
	}
	if err != nil {
		return join.Source{}, err
	}
	summaries, err := a.Store.shareLinkSummaries(ctx, []sharelink.Link{link})
	if err != nil {
		return join.Source{}, err
	}
	summary, ok := summaries[link.ID]
	if !ok {
		return join.Source{}, join.ErrNotFound
	}
	return join.Source{Via: join.LinkVia(link.ID), Text: summary.from()}, nil
}

// from names a link by its maker and story. The title is quoted, so it
// cannot pass for Tidings' own words.
func (s shareLinkSummary) from() string { return s.Maker + "’s link to “" + s.Title + "”" }

// requestLabels names where each waiting request came from.
func (s *Store) requestLabels(ctx context.Context, requests []join.Request) (map[string]string, error) {
	labels := map[string]string{"form": "Ask to join page"}
	var links []sharelink.Link
	for _, r := range requests {
		if id, ok := join.ParseLinkVia(r.Via); ok {
			links = append(links, sharelink.Link{ID: id})
		}
	}
	summaries, err := s.shareLinkSummaries(ctx, links)
	if err != nil {
		return nil, err
	}
	for id, summary := range summaries {
		labels[join.LinkVia(id)] = summary.from()
	}
	return labels, nil
}

// includedHighlights counts the highlights among a link's include values.
func includedHighlights(include string) int {
	n := 0
	for _, value := range strings.Fields(include) {
		if _, ok := highlightID(value); ok {
			n++
		}
	}
	return n
}
