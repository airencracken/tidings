// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build preview

package reader

import (
	"cmp"
	"context"
	"errors"
	"hash/fnv"
	"slices"
	"strconv"
	"strings"
	"time"
)

// This file is for scripts/lookpreview only. The server is built without it.

// PreviewStory is a story to judge. Picked says which of "new", "old" and
// "near" chose it: this version's list, the rules before it, or the stories
// just short of the new list's cutoff.
type PreviewStory struct {
	ID        int64    `json:"id,omitempty"`
	Title     string   `json:"title"`
	Opening   string   `json:"opening,omitempty"`
	Source    string   `json:"source"`
	URL       string   `json:"url"`
	Reason    string   `json:"reason"`
	Followed  bool     `json:"followed"`
	Published int64    `json:"published"`
	Picked    []string `json:"picked_by"`
	About     string   `json:"about"`
	Want      string   `json:"want"`
	Note      string   `json:"note"`
}

// PreviewListed stores directory stories as the weekly check does.
func (a *App) PreviewListed(ctx context.Context, address string, stories []Entry, now time.Time) error {
	if _, err := a.Store.DB.ExecContext(ctx, "INSERT INTO catalog_profiles(url) VALUES(?) ON CONFLICT(url) DO NOTHING", address); err != nil {
		return err
	}
	return a.Store.saveProfileStories(ctx, address, stories, "", "", now)
}

// PreviewReady reads the stories already stored, as the server does in the
// background.
func (a *App) PreviewReady(ctx context.Context, now time.Time) error {
	a.forgetProfiles()
	return errors.Join(a.readSenses(ctx, now), a.learnMutes(ctx, now))
}

// PreviewSet picks stories to judge for a member, in an order that gives away
// nothing about where each came from. Stories whose address is in judged were
// answered before and are left out.
func (a *App) PreviewSet(ctx context.Context, uid int64, now time.Time, judged map[string]bool) (interests []string, set []PreviewStory, err error) {
	r, err := a.lookReader(ctx, uid, now)
	if err != nil {
		return nil, nil, err
	}
	for _, i := range r.saved {
		name := i.Phrase
		if i.About != "" {
			name += " (" + i.About + ")"
		}
		interests = append(interests, name)
	}
	before := map[string]bool{}
	for address := range judged {
		before[lookKey(0, address)] = true
	}
	at := map[string]int{}
	add := func(s lookStory, by string) {
		if i, ok := at[s.Key]; ok {
			set[i].Picked = append(set[i].Picked, by)
			return
		}
		at[s.Key] = len(set)
		set = append(set, PreviewStory{ID: s.ID, Title: s.Title, Opening: cardExcerpt(lookOpening(strings.TrimSuffix(s.Body, "…"))), Source: s.Source, URL: s.URL, Reason: s.RecommendationReason, Followed: s.ID != 0, Published: s.Published, Picked: []string{by}})
	}
	view, err := a.lookWithout(ctx, uid, now, 0, func(key string) bool { return before[key] })
	if err != nil {
		return nil, nil, err
	}
	for _, s := range view.Stories {
		add(s, "new")
	}
	// The old rules' stories, with their reasons in the new page's words.
	old, err := a.Store.recommendations(ctx, uid, Filter{}, now)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range old {
		s := lookStory{Entry: e, Key: lookKey(e.ID, e.URL)}
		if before[s.Key] {
			continue
		}
		var topics, body, article string
		if err := a.Store.DB.QueryRowContext(ctx, `SELECT `+topicsFor(uid)+`,substr(e.body,1,16000),
 coalesce((SELECT substr(c.body,1,16000) FROM article_copies c WHERE c.entry_id=e.id AND c.user_id=?),'') FROM entries e WHERE e.id=?`, uid, e.ID).Scan(&topics, &body, &article); err != nil {
			return nil, nil, err
		}
		phrases := make([]readingInterest, len(r.interests))
		for i, interest := range r.interests {
			phrases[i] = interest.readingInterest
		}
		rule := bestTopicMatch(phrases, storyFields(e.Title, decodeTopics(topics), body, article))
		about := ""
		for _, i := range r.saved {
			if i.Phrase == rule.Interest.Phrase && !rule.Interest.Learned {
				about = i.About
			}
		}
		s.RecommendationReason = lookMatch{interest: lookInterest{readingInterest: rule.Interest, About: about}, rule: rule}.reason()
		add(s, "old")
	}
	near, err := a.previewNear(ctx, uid, r, now, before)
	if err != nil {
		return nil, nil, err
	}
	for _, s := range near {
		add(s, "near")
	}
	order := func(s PreviewStory) uint32 {
		h := fnv.New32a()
		_, _ = h.Write([]byte(strconv.FormatInt(now.Unix(), 10) + s.URL + s.Title))
		return h.Sum32()
	}
	slices.SortFunc(set, func(x, y PreviewStory) int { return cmp.Compare(order(x), order(y)) })
	return interests, set, nil
}

// previewNear are up to six unread stories just short of the cutoff that no
// rule matches, spread over the member's interests.
func (a *App) previewNear(ctx context.Context, uid int64, r lookReader, now time.Time, before map[string]bool) ([]lookStory, error) {
	where, args := entryWhere(uid, Filter{View: interestView})
	rows, err := a.Store.DB.QueryContext(ctx, `SELECT e.id,e.title,e.url,e.published,f.title,substr(e.body,1,16000),`+topicsFor(uid)+`
 FROM entries e JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=? WHERE e.published>=? AND `+where,
		append([]any{uid, now.AddDate(0, 0, -recommendationDays).Unix()}, args...)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var all []lookStory
	for rows.Next() {
		var s lookStory
		var topics string
		if err := rows.Scan(&s.ID, &s.Title, &s.URL, &s.Published, &s.Source, &s.Body, &topics); err != nil {
			return nil, err
		}
		s.sense = a.senses.of(r.net, s.Title, s.Body)
		if _, shown := suits(r.interests, storyFields(s.Title, decodeTopics(topics), s.Body, ""), s.sense, true); shown {
			continue
		}
		for _, i := range r.interests {
			if near := i.sense.Near(s.sense); !i.Learned && near > s.rank && near >= nearEnough-0.12 {
				s.rank, s.subject, s.RecommendationReason = near, i.Words, lookMatch{interest: i}.reason()
			}
		}
		if s.Key = lookKey(s.ID, s.URL); s.subject != "" && !before[s.Key] {
			all = append(all, s)
		}
	}
	slices.SortFunc(all, func(x, y lookStory) int { return cmp.Compare(y.rank, x.rank) })
	var out []lookStory
	for most := 1; most <= 6 && len(out) < 6; most++ {
		count := map[string]int{}
		for _, s := range out {
			count[s.subject]++
		}
		for _, s := range all {
			if len(out) < 6 && count[s.subject] < most && !slices.ContainsFunc(out, func(o lookStory) bool { return o.Key == s.Key }) {
				count[s.subject]++
				out = append(out, s)
			}
		}
	}
	return out, rows.Err()
}
