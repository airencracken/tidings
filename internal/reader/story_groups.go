// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"strings"
	"time"
	"unicode"
)

const (
	storyRepeatWindow     = int64(3 * 24 * time.Hour / time.Second)
	recentSourceStories   = 256
	backfillStories       = 4000
	repeatComparisonLimit = 48
	maxStoryVersions      = 8
)

// StoryVersion identifies another entry in the same story by its original ID.
type StoryVersion struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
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
	return CleanArticleURL(address)
}

func likelyRepeat(a, b repeatCandidate) bool {
	if a.feed != b.feed || a.published < b.published || uint64(a.published)-uint64(b.published) > uint64(storyRepeatWindow) {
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
	return (overlap >= 4 && overlap == mostWords) || (overlap >= 5 && overlap*5 >= mostWords*4) ||
		(overlap >= 3 && overlap*5 >= mostWords*3 && len(a.body) >= 200 && a.body == b.body)
}

// matchStoryVersions processes a chronological, source-ordered sample. Each
// version must match the anchor itself. Established groups keep their anchors
// as the source's recent sample moves forward.
func matchStoryVersions(ctx context.Context, tx *sql.Tx, sample string, args ...any) error {
	rows, err := tx.QueryContext(ctx, `SELECT recent.id,recent.feed_id,recent.published,recent.title,recent.url,recent.body,
  coalesce(v.anchor_id,0),(SELECT count(*) FROM story_variants member WHERE member.anchor_id=recent.id)
  FROM (`+sample+`) recent LEFT JOIN story_variants v ON v.entry_id=recent.id
  ORDER BY recent.feed_id,recent.published,recent.id`, args...)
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
	var feed int64
	for _, story := range stories {
		if story.feed != feed {
			anchors, feed = anchors[:0], story.feed
		}
		if story.anchor != 0 {
			continue
		}
		story.url = repeatURL(story.url)
		story.terms, story.qualifiers = storyTerms(story.title)
		story.body = strings.Join(strings.Fields(strings.ToLower(story.body)), " ")
		matched := false
		if story.members == 0 {
			for i := len(anchors) - 1; i >= 0; i-- {
				anchor := &anchors[i]
				if anchor.members >= maxStoryVersions-1 || !likelyRepeat(story, *anchor) {
					continue
				}
				if _, err := tx.ExecContext(ctx, "INSERT INTO story_variants(entry_id,anchor_id) VALUES(?,?)", story.id, anchor.id); err != nil {
					return err
				}
				anchor.members++
				matched = true
				break
			}
		}
		if !matched {
			anchors = append(anchors, story)
			if len(anchors) > repeatComparisonLimit {
				anchors = anchors[1:]
			}
		}
	}
	return nil
}

const storySample = `SELECT id,feed_id,published,title,url,substr(body,1,800) AS body FROM entries WHERE import_owner IS NULL`

func recentStoryGroups(ctx context.Context, tx *sql.Tx, feedID int64) error {
	return matchStoryVersions(ctx, tx, storySample+` AND feed_id=? ORDER BY published DESC,id DESC LIMIT ?`, feedID, recentSourceStories)
}

// Rank only grouped entries and apply the shelf's filters before choosing a
// representative. Pagination cursors belong to representatives, so they do
// not participate in this ranking.
func storyVersionCTE(uid int64, f Filter) (string, []any) {
	f.CursorID = 0
	where, args := entryWhere(uid, f)
	return `WITH grouped_entries AS (
  SELECT entry_id,anchor_id FROM story_variants
  UNION SELECT anchor_id,anchor_id FROM story_variants
), story_versions AS (
  SELECT e.id,e.title,g.anchor_id,
    row_number() OVER (PARTITION BY g.anchor_id ORDER BY e.published DESC,e.id DESC) AS position
  FROM grouped_entries g JOIN entries e ON e.id=g.entry_id JOIN feeds f ON f.id=e.feed_id
  LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
  WHERE ` + where + `
)`, append([]any{uid}, args...)
}

const otherStoryVersions = `(SELECT json_group_array(json_object('id',v.id,'title',v.title) ORDER BY v.position)
  FROM story_versions v WHERE v.anchor_id=sv.anchor_id AND v.id<>e.id)`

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
WHERE e.id NOT IN (SELECT id FROM picked) AND coalesce(st.skipped,0)=0 AND `+visible+`
ON CONFLICT(user_id,entry_id) DO UPDATE SET read=1`, string(picked), uid, uid, uid, uid)
	return err
}
