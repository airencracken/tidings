// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"
)

const storyFollowDuration = 14 * 24 * time.Hour
const maxFollowedStories = 30

var errStoryFollowLimit = errors.New("remove an older followed story before following another")

type followedStory struct {
	ID, SeedID, Ends, NewCount int64
	Title                      string
	Active, Available          bool
}

type followedArticle struct {
	Entry
	Kind string
	New  bool
}

// A saved story remains accessible through the same exception as the normal
// story view. Every automatic match is checked against the reader's current
// access again when displayed.
const followedStoryAccess = "(" + visible + " OR coalesce(st.saved,0)=1 OR " + ownPage + ")"

func (s *Store) followStory(ctx context.Context, uid, id int64, now time.Time) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	existing, err := storyFollowForEntry(ctx, tx, uid, id)
	if err != nil {
		return 0, err
	}
	if existing != 0 {
		return existing, nil
	}

	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM followed_stories WHERE user_id=?", uid).Scan(&count); err != nil {
		return 0, err
	}
	if count >= maxFollowedStories {
		return 0, errStoryFollowLimit
	}

	var followID int64
	err = tx.QueryRowContext(ctx, `INSERT INTO followed_stories(user_id,seed_id,starts,ends)
 SELECT ?,e.id,?,? FROM entries e LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
 WHERE e.id=? AND `+followedStoryAccess+`
 AND EXISTS(SELECT 1 FROM users WHERE id=? AND suspended=0 AND join_nonce IS NULL) RETURNING id`,
		uid, now.Unix(), now.Add(storyFollowDuration).Unix(), uid, id, uid, uid, uid).Scan(&followID)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO followed_story_articles(follow_id,entry_id,kind)
 SELECT ?,peer.id,'version' FROM entries e JOIN entries peer ON peer.id IN (`+relatedStoryIDs+`)
 LEFT JOIN states marker ON marker.entry_id=peer.id AND marker.user_id=?
 WHERE e.id=? AND peer.id<>e.id AND (`+visibleStoryPeer+` OR coalesce(marker.saved,0)=1)
 AND NOT `+splitFrom(strconv.FormatInt(uid, 10), "e.id,peer.id"),
		followID, uid, id, uid, uid); err != nil {
		return 0, err
	}
	return followID, tx.Commit()
}

func storyFollowForEntry(ctx context.Context, db entryQueryer, uid, id int64) (int64, error) {
	var follow int64
	err := db.QueryRowContext(ctx, `SELECT f.id FROM entries e LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
 JOIN followed_stories f ON f.user_id=? AND (f.seed_id=e.id OR (f.seed_id IN (`+relatedStoryIDs+`) AND NOT `+splitFrom("f.user_id", "e.id,f.seed_id")+`) OR EXISTS(
   SELECT 1 FROM followed_story_articles a WHERE a.follow_id=f.id AND a.entry_id=e.id AND a.hidden=0))
 JOIN entries seed ON seed.id=f.seed_id
 LEFT JOIN states seed_state ON seed_state.entry_id=seed.id AND seed_state.user_id=f.user_id
 WHERE e.id=? AND `+followedStoryAccess+` AND `+seedStoryAccess+` ORDER BY f.id LIMIT 1`, uid, uid, id, uid, uid, uid, uid).Scan(&follow)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return follow, err
}

func (s *Store) followings(ctx context.Context, uid, id int64, now time.Time) ([]followedStory, error) {
	rows, err := s.DB.QueryContext(ctx, `WITH owned AS (
 SELECT f.id,f.seed_id,f.user_id,e.title,f.ends,f.starts,`+followedStoryAccess+` AS available
 FROM followed_stories f JOIN entries e ON e.id=f.seed_id
 LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=f.user_id
 WHERE f.user_id=? AND (?=0 OR f.id=?)
)
SELECT f.id, f.seed_id, CASE WHEN f.available THEN f.title ELSE 'Story unavailable' END, f.ends, f.available,
 CASE WHEN f.available THEN (SELECT count(*) FROM followed_story_articles a JOIN entries peer ON peer.id=a.entry_id
   LEFT JOIN states marker ON marker.entry_id=peer.id AND marker.user_id=f.user_id
   WHERE a.follow_id=f.id AND a.kind='update' AND a.hidden=0
   AND coalesce(marker.read,0)=0 AND coalesce(marker.skipped,0)=0 AND (`+visibleStoryPeer+` OR coalesce(marker.saved,0)=1)) ELSE 0 END
 FROM owned f ORDER BY f.ends>? DESC, f.starts DESC, f.id DESC`,
		uid, uid, uid, id, id, uid, uid, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var stories []followedStory
	for rows.Next() {
		var story followedStory
		if err := rows.Scan(&story.ID, &story.SeedID, &story.Title, &story.Ends, &story.Available, &story.NewCount); err != nil {
			return nil, err
		}
		story.Active = story.Ends > now.Unix()
		stories = append(stories, story)
	}
	return stories, rows.Err()
}

func (s *Store) followedArticles(ctx context.Context, uid, id int64) ([]followedArticle, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT e.id,e.title,coalesce(nullif(e.site,''),feeds.title),e.published,coalesce(st.read,0),
  coalesce(a.kind,'seed'),coalesce(a.kind='update' AND coalesce(st.read,0)=0,0)
 FROM followed_stories f JOIN entries seed ON seed.id=f.seed_id
 LEFT JOIN states seed_state ON seed_state.entry_id=seed.id AND seed_state.user_id=f.user_id
 JOIN entries e ON e.id=seed.id OR e.id IN (SELECT entry_id FROM followed_story_articles WHERE follow_id=f.id AND hidden=0)
 JOIN feeds ON feeds.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=f.user_id
 LEFT JOIN followed_story_articles a ON a.entry_id=e.id AND a.follow_id=f.id
 WHERE f.id=? AND f.user_id=? AND `+seedStoryAccess+` AND `+followedStoryAccess+`
 AND (e.id=seed.id OR coalesce(st.skipped,0)=0)
 ORDER BY e.id=seed.id DESC,e.published DESC,e.id DESC LIMIT 200`,
		id, uid, uid, uid, uid, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var articles []followedArticle
	for rows.Next() {
		var article followedArticle
		if err := rows.Scan(&article.ID, &article.Title, &article.Source, &article.Published, &article.Read, &article.Kind, &article.New); err != nil {
			return nil, err
		}
		articles = append(articles, article)
	}
	return articles, rows.Err()
}

var seedStoryAccess = strings.NewReplacer("e.", "seed.", "st.", "seed_state.").Replace(followedStoryAccess)

func (s *Store) changeFollowedStory(ctx context.Context, uid, follow, entry int64, action string, now time.Time) error {
	var result sql.Result
	var err error
	switch action {
	case "remove":
		result, err = s.DB.ExecContext(ctx, "DELETE FROM followed_stories WHERE user_id=? AND id=?", uid, follow)
	case "renew":
		result, err = s.DB.ExecContext(ctx, `UPDATE followed_stories SET ends=?
 WHERE id=? AND user_id=? AND EXISTS(
 SELECT 1 FROM entries e LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
 WHERE e.id=followed_stories.seed_id AND `+followedStoryAccess+`)`,
			now.Add(storyFollowDuration).Unix(), follow, uid, uid, uid, uid)
	case "hide":
		result, err = s.DB.ExecContext(ctx, `UPDATE followed_story_articles SET hidden=1 WHERE follow_id=? AND entry_id=?
 AND EXISTS(SELECT 1 FROM followed_stories WHERE id=? AND user_id=?)`, follow, entry, follow, uid)
	default:
		return sql.ErrNoRows
	}
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed == 0 {
		err = sql.ErrNoRows
	}
	return err
}
