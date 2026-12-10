// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"net/url"
	"strings"
	"time"
	"unicode"
)

const (
	storyRepeatWindow      = int64(3 * 24 * time.Hour / time.Second)
	recentSourceStories    = 256
	recentPublisherStories = 2000
	backfillStories        = 4000
)

// StoryVersion identifies another entry in the same story by its original ID.
type StoryVersion struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Source string `json:"source"`
}

type repeatCandidate struct {
	id, feed, published, anchor int64
	members                     int
	url, title, body            string
	terms, qualifiers           map[string]bool
}

func storyTerms(title string) (words, qualifiers map[string]bool) {
	words, qualifiers = map[string]bool{}, map[string]bool{}
	for _, word := range strings.FieldsFunc(strings.ToLower(title), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	}) {
		switch word {
		case "a", "an", "and", "as", "at", "by", "for", "from", "in", "is", "it", "of", "on", "or", "the", "to", "with":
			continue
		case "no", "not", "never", "without":
			qualifiers[word] = true
			continue
		}
		if strings.IndexFunc(word, unicode.IsNumber) >= 0 {
			qualifiers[word] = true
			continue
		}
		words[word] = true
	}
	return words, qualifiers
}

func repeatURL(raw string) string {
	address, err := WebURL(raw)
	if err != nil {
		return ""
	}
	address = CleanArticleURL(address)
	u, _ := url.Parse(address)
	if strings.Trim(u.Path, "/") == "" && u.RawQuery == "" {
		return ""
	}
	return address
}

func likelyRepeat(a, b repeatCandidate) bool {
	if a.published < b.published || uint64(a.published)-uint64(b.published) > uint64(storyRepeatWindow) {
		return false
	}
	if a.url != "" && a.url == b.url {
		return true
	}
	if !maps.Equal(a.qualifiers, b.qualifiers) {
		return false
	}
	overlap := 0
	for word := range a.terms {
		if b.terms[word] {
			overlap++
		}
	}
	mostWords := max(len(a.terms), len(b.terms))
	if a.feed == b.feed && ((overlap >= 4 && overlap == mostWords) || (overlap >= 5 && overlap*5 >= mostWords*4) ||
		(overlap >= 3 && overlap*5 >= mostWords*3 && len(a.body) >= 200 && a.body == b.body)) {
		return true
	}
	return (overlap >= 5 && overlap == mostWords) || (overlap >= 6 && overlap*5 >= mostWords*4) ||
		(overlap >= 2 && sharedStoryPassage(a, b))
}

// Look for an intact excerpt that contains supporting details from both
// headlines. This discounts generic passages shared by unrelated articles.
func sharedStoryPassage(a, b repeatCandidate) bool {
	if len(a.body) < 65 || len(b.body) < 65 {
		return false
	}
	const passageWords = 10
	left, right := strings.Fields(a.body), " "+b.body+" "
	for start := 0; start+passageWords <= len(left); start++ {
		passage := left[start : start+passageWords]
		var first string
		for _, word := range passage {
			if !a.terms[word] || !b.terms[word] {
				continue
			}
			if first != "" && word != first {
				if strings.Contains(right, " "+strings.Join(passage, " ")+" ") {
					return true
				}
				break
			}
			first = word
		}
	}
	return false
}

// Each version matches its anchor directly, so overlapping headlines cannot
// chain unrelated stories together. A refresh only adds matches involving its
// own feed, while an upgrade revisits the bounded recent shelf across feeds.
func matchStoryVersions(ctx context.Context, tx *sql.Tx, feedID int64, sample string, args ...any) error {
	rows, err := tx.QueryContext(ctx, `SELECT recent.id,recent.feed_id,recent.published,recent.title,recent.url,recent.body,
  coalesce(v.anchor_id,0),EXISTS(SELECT 1 FROM story_variants member WHERE member.anchor_id=recent.id)
  FROM (`+sample+`) recent LEFT JOIN story_variants v ON v.entry_id=recent.id
  ORDER BY recent.published,recent.id`, args...)
	if err != nil {
		return err
	}
	var stories []repeatCandidate
	for rows.Next() {
		var e repeatCandidate
		if err := rows.Scan(&e.id, &e.feed, &e.published, &e.title, &e.url, &e.body, &e.anchor, &e.members); err != nil {
			rows.Close()
			return err
		}
		stories = append(stories, e)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var anchors []repeatCandidate
	byLink := map[string][]int{}
	byTerm := map[string][]int{}
	votes := map[int]int{}
	addAnchor := func(story repeatCandidate) {
		index := len(anchors)
		anchors = append(anchors, story)
		if story.url != "" {
			byLink[story.url] = append(byLink[story.url], index)
		}
		for word := range story.terms {
			byTerm[word] = append(byTerm[word], index)
		}
	}
	for i := range stories {
		story := &stories[i]
		if story.anchor != 0 {
			continue
		}
		story.url = repeatURL(story.url)
		story.terms, story.qualifiers = storyTerms(story.title)
		story.body = strings.Join(strings.FieldsFunc(strings.ToLower(story.body), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
		}), " ")
		if story.members != 0 {
			addAnchor(*story)
		}
	}
	for _, story := range stories {
		if story.anchor != 0 || story.members != 0 {
			continue
		}
		best := -1
		canMatch := func(index int) bool {
			anchor := anchors[index]
			if feedID != 0 && story.feed != feedID && anchor.feed != feedID {
				return false
			}
			if story.published < anchor.published {
				return likelyRepeat(anchor, story)
			}
			return likelyRepeat(story, anchor)
		}
		for _, index := range byLink[story.url] {
			if canMatch(index) {
				best = index
			}
		}
		if best < 0 {
			clear(votes)
			for word := range story.terms {
				for _, index := range byTerm[word] {
					votes[index]++
				}
			}
			for index, overlap := range votes {
				if overlap >= 2 && index > best && canMatch(index) {
					best = index
				}
			}
		}
		if best >= 0 {
			if _, err := tx.ExecContext(ctx, "INSERT INTO story_variants(entry_id,anchor_id) VALUES(?,?)", story.id, anchors[best].id); err != nil {
				return err
			}
			continue
		}
		addAnchor(story)
	}
	return nil
}

const storySample = `SELECT id,feed_id,published,title,url,substr(body,1,1000) AS body FROM entries WHERE import_owner IS NULL`
const newestStoryIDs = `SELECT id FROM entries WHERE import_owner IS NULL ORDER BY published DESC,id DESC LIMIT ?`

func regroupRecentStories(ctx context.Context, tx *sql.Tx) error {
	// Preserve any older group that straddles the backfill boundary.
	_, err := tx.ExecContext(ctx, `WITH sample AS MATERIALIZED (`+newestStoryIDs+`)
DELETE FROM story_variants WHERE anchor_id IN sample AND anchor_id NOT IN (
  SELECT anchor_id FROM story_variants WHERE entry_id NOT IN sample
)`, backfillStories)
	if err != nil {
		return err
	}
	return matchStoryVersions(ctx, tx, 0, storySample+` AND id IN (`+newestStoryIDs+`)`, backfillStories)
}

func recentStoryGroups(ctx context.Context, tx *sql.Tx, feedID int64) error {
	return matchStoryVersions(ctx, tx, feedID, `WITH local AS MATERIALIZED (
  SELECT id,published FROM entries WHERE feed_id=? AND import_owner IS NULL ORDER BY published DESC,id DESC LIMIT ?
), nearby AS (
  SELECT id FROM entries WHERE import_owner IS NULL AND feed_id<>?
  AND published BETWEEN (SELECT min(published) FROM local)-? AND (SELECT max(published) FROM local)+?
  ORDER BY published DESC,id DESC LIMIT ?
), sample AS MATERIALIZED (SELECT id FROM local UNION ALL SELECT id FROM nearby)
`+storySample+` AND id IN (SELECT id FROM sample UNION SELECT anchor_id FROM story_variants WHERE entry_id IN sample)`,
		feedID, recentSourceStories, feedID, storyRepeatWindow, storyRepeatWindow, recentPublisherStories)
}

// storyVersionPeers selects the other versions of the candidate story
// (alias cand) that pass the shelf's filters. It names its own tables e, f
// and st so the shelf's WHERE clause applies to the peers unchanged; inside
// it those aliases shadow the outer query's. Pagination cursors belong to
// representatives, so they do not apply to peers. Only stories that have
// versions do any work here, so the cost no longer grows with every story
// group the household has collected.
func storyVersionPeers(uid int64, f Filter) (string, []any) {
	f.CursorID = 0
	where, args := entryWhere(uid, f)
	return ` FROM entries e JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
  WHERE e.id<>cand.id AND e.id IN (` + candidateVersionIDs + `) AND ` + where, append([]any{uid}, args...)
}

// newerStoryVersion finds a peer that would represent the story instead:
// the newest version that passes the filters leads its group.
func newerStoryVersion(peers string) string {
	return `SELECT 1` + peers + ` AND (e.published,e.id)>(cand.published,cand.id)`
}

// otherStoryVersions lists the peers, newest first.
func otherStoryVersions(peers string) string {
	return `(SELECT json_group_array(json_object('id',e.id,'title',e.title,'source',f.title) ORDER BY e.published DESC,e.id DESC)` + peers + `)`
}

const candidateAnchor = `coalesce((SELECT anchor_id FROM story_variants v WHERE v.entry_id=cand.id),cand.id)`
const candidateVersionIDs = `SELECT ` + candidateAnchor + ` UNION ALL SELECT entry_id FROM story_variants WHERE anchor_id=` + candidateAnchor

const storyAnchor = `coalesce((SELECT anchor_id FROM story_variants v WHERE v.entry_id=e.id),e.id)`
const relatedStoryIDs = `SELECT ` + storyAnchor + ` UNION ALL SELECT entry_id FROM story_variants WHERE anchor_id=` + storyAnchor

var visibleStoryPeer = strings.NewReplacer("e.", "peer.", "st.", "marker.").Replace(visible)

func storyVersionHasState(condition string) string {
	return `EXISTS (SELECT 1 FROM states marker JOIN entries peer ON peer.id=marker.entry_id
 WHERE marker.user_id=? AND ` + condition + ` AND peer.id<>e.id AND peer.id IN (` + relatedStoryIDs + `) AND ` + visibleStoryPeer + `)`
}

func withoutHandledStoryVersions(where string, args []any, uid int64, unread bool) (string, []any) {
	condition := `marker.skipped=1`
	if unread {
		condition = `(marker.skipped=1 OR marker.read=1)`
	}
	return where + ` AND NOT ` + storyVersionHasState(condition), append(args, uid, uid, uid)
}

func markStoryVersionsUnread(ctx context.Context, tx *sql.Tx, uid, id int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE states SET read=0 WHERE user_id=? AND read=1 AND entry_id IN (
 SELECT peer.id FROM entries e JOIN entries peer ON peer.id IN (`+relatedStoryIDs+`)
 JOIN states marker ON marker.entry_id=peer.id AND marker.user_id=?
 WHERE e.id=? AND `+visibleStoryPeer+`)`, uid, uid, id, uid, uid)
	return err
}

func decodeStoryVersions(entry *Entry, raw string) error {
	if raw == "[]" {
		return nil
	}
	return json.Unmarshal([]byte(raw), &entry.OtherVersions)
}

func markStoryVersionsRead(ctx context.Context, tx *sql.Tx, uid int64, ids []int64) error {
	picked, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `WITH picked AS (
  SELECT value AS id FROM json_each(?)
), anchors AS (
  SELECT coalesce(v.anchor_id,p.id) AS id
  FROM picked p LEFT JOIN story_variants v ON v.entry_id=p.id
  WHERE v.entry_id IS NOT NULL OR EXISTS(SELECT 1 FROM story_variants member WHERE member.anchor_id=p.id)
), versions AS (
  SELECT id FROM anchors UNION
  SELECT v.entry_id FROM story_variants v JOIN anchors a ON a.id=v.anchor_id
)
INSERT INTO states(user_id,entry_id,read)
SELECT ?,e.id,1 FROM versions v JOIN entries e ON e.id=v.id
LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
WHERE e.id NOT IN (SELECT id FROM picked) AND coalesce(st.skipped,0)=0 AND (`+visible+` OR coalesce(st.saved,0)=1)
ON CONFLICT(user_id,entry_id) DO UPDATE SET read=1`, string(picked), uid, uid, uid, uid)
	return err
}
