// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

type followCandidate struct {
	id, anchor, published int64
	url, title, body      string
	terms, detail         map[string]bool
}

var followerVisible = strings.ReplaceAll(followedStoryAccess, "?", "f.user_id")
var followerMuted = strings.ReplaceAll(storyMuted, "?", "f.user_id")
var followerKeywordMuted = strings.ReplaceAll(keywordMuted, "?", "f.user_id")
var followerOutsideKeeps = strings.ReplaceAll(outsideSourceKeeps, "?", "f.user_id")

func storyFollowCandidates(ctx context.Context, tx *sql.Tx, feedID int64, now time.Time) ([]followCandidate, error) {
	rows, err := tx.QueryContext(ctx, `SELECT f.id,CASE WHEN `+splitFrom("f.user_id", "e.id")+` THEN -e.id ELSE `+storyAnchor+` END,e.published,e.url,e.title,substr(e.body,1,2000)
 FROM followed_stories f JOIN users u ON u.id=f.user_id AND u.suspended=0 AND u.join_nonce IS NULL
 JOIN entries e ON e.id=f.seed_id
 LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=f.user_id
 WHERE f.ends>? AND `+followerVisible+`
 AND (EXISTS(SELECT 1 FROM subscriptions sub WHERE sub.user_id=f.user_id AND sub.feed_id=?)
   OR (u.group_optin=1 AND EXISTS(SELECT 1 FROM group_feeds WHERE feed_id=?)))`,
		now.Unix(), feedID, feedID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var seeds []followCandidate
	for rows.Next() {
		var seed followCandidate
		if err := rows.Scan(&seed.id, &seed.anchor, &seed.published, &seed.url, &seed.title, &seed.body); err != nil {
			return nil, err
		}
		seed.prepare()
		seeds = append(seeds, seed)
	}
	return seeds, rows.Err()
}

func (c *followCandidate) prepare() {
	c.url = repeatURL(c.url)
	c.terms, _ = storyTerms(c.title)
	c.detail, _ = storyTerms(c.body)
	for _, word := range strings.Fields("after says said news update updates latest live new will could first today report reports people officials city around over about from this their they what when where which why more less into than been have were that") {
		delete(c.terms, word)
		delete(c.detail, word)
	}
}

// Follow-ups may change dates or outcomes. Require shared details about the
// specific event and compare directly to the starting story to avoid chaining.
func possibleStoryUpdate(seed, article followCandidate) bool {
	if article.published < seed.published && uint64(seed.published)-uint64(article.published) > uint64((24*time.Hour)/time.Second) {
		return false
	}
	if seed.url != "" && seed.url == article.url {
		return true
	}
	shared := 0
	supported := 0
	for word := range seed.terms {
		if article.terms[word] {
			shared++
			if article.detail[word] && seed.detail[word] {
				supported++
			}
		}
	}
	shorter := min(len(seed.terms), len(article.terms))
	return (shared >= 5 && shared*5 >= shorter*4) ||
		(shared >= 4 && shared*2 >= shorter && supported >= 3) ||
		(shared >= 3 && shared*5 >= shorter*3 && supported >= 2)
}

func recordStoryFollowUpdates(ctx context.Context, tx *sql.Tx, fid int64, articles []followCandidate, now time.Time) error {
	if len(articles) == 0 {
		return nil
	}
	seeds, err := storyFollowCandidates(ctx, tx, fid, now)
	if err != nil || len(seeds) == 0 {
		return err
	}
	for _, article := range articles {
		if err := tx.QueryRowContext(ctx, `SELECT `+storyAnchor+` FROM entries e WHERE e.id=?`, article.id).Scan(&article.anchor); err != nil {
			return err
		}
		article.prepare()
		for _, seed := range seeds {
			kind := "version"
			if seed.anchor != article.anchor {
				if !possibleStoryUpdate(seed, article) {
					continue
				}
				kind = "update"
			}
			// If a later article is another edition of a follow-up already
			// in the timeline, keep it visible as a version without a new count.
			if _, err := tx.ExecContext(ctx, `INSERT INTO followed_story_articles(follow_id,entry_id,kind)
 SELECT f.id,e.id,CASE WHEN EXISTS(
   SELECT 1 FROM followed_story_articles previous LEFT JOIN story_variants variant ON variant.entry_id=previous.entry_id
   WHERE previous.follow_id=f.id AND coalesce(variant.anchor_id,previous.entry_id)=?
 ) THEN 'version' ELSE ? END
 FROM entries e JOIN followed_stories f ON f.id=? WHERE e.id=?
 AND NOT `+followerMuted+` AND NOT `+followerKeywordMuted+` AND NOT `+followerOutsideKeeps+`
 ON CONFLICT(follow_id,entry_id) DO NOTHING`, article.anchor, kind, seed.id, article.id); err != nil {
				return err
			}
		}
	}
	return nil
}
