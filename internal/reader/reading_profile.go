// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"time"
)

// A reader's taste, for discovery, is the subject words of the stories they
// opened, read and saved in the last month, set against the words of the
// stories they skipped. It is built from their own history for each
// request, on their server, and never stored or shared with anyone.

const (
	// readingStories caps how much history one request reads.
	readingStories = 400
	// readingLeast is how many liked stories a taste needs before it says
	// more than the reader's subscriptions do.
	readingLeast = 8
	// followedStories describe a reader with little history.
	followedStories = 150
)

type readingTaste struct {
	like, avoid termVector
	// fromReading is false when the reader's subscriptions stood in for a
	// history too short to go on.
	fromReading bool
	// liked are the stories behind it, newest first.
	liked []likedStory
}

// reason says which words a source shares, and whether they come from what the
// member read or only from the sources they follow.
func (t readingTaste) reason(shared []string) string {
	if t.fromReading {
		return "Close to your reading: " + listWords(shared)
	}
	return "Close to what you follow: " + listWords(shared)
}

type likedStory struct {
	feed int64
	Entry
}

func (s *Store) readingTaste(ctx context.Context, uid int64, now time.Time) (readingTaste, error) {
	since := now.AddDate(0, 0, -recommendationDays).Unix()
	rows, err := s.DB.QueryContext(ctx, `
WITH opened AS (
  SELECT DISTINCT entry_id FROM story_visits WHERE user_id=? AND opened BETWEEN ? AND ?
), marked AS (
  SELECT st.entry_id FROM states st JOIN entries e ON e.id=st.entry_id
  WHERE st.user_id=? AND (st.saved=1 OR st.skipped=1 OR st.read=1) AND e.published BETWEEN ? AND ?
)
SELECT e.feed_id,e.published,e.title,substr(e.body,1,?),
       (e.id IN (SELECT entry_id FROM opened)) + coalesce(st.read,0) + 2*coalesce(st.saved,0),
       coalesce(st.skipped,0)
FROM entries e LEFT JOIN states st ON st.user_id=? AND st.entry_id=e.id
WHERE e.id IN (SELECT entry_id FROM opened UNION SELECT entry_id FROM marked)
  AND (e.import_owner IS NULL OR e.import_owner=?)
ORDER BY e.published DESC,e.id DESC LIMIT ?`,
		uid, since, now.Unix(), uid, since, now.Unix(), profileText*4, uid, uid, readingStories)
	if err != nil {
		return readingTaste{}, err
	}
	defer rows.Close()
	var liked, skipped []string
	var weights []float64
	var stories []likedStory
	for rows.Next() {
		var title, body string
		var story likedStory
		var strength, skip int
		if err := rows.Scan(&story.feed, &story.Published, &title, &body, &strength, &skip); err != nil {
			return readingTaste{}, err
		}
		text := storyTopicText(title, body)
		switch {
		case skip == 1:
			skipped = append(skipped, text)
		case strength > 0:
			liked = append(liked, text)
			story.Title, story.Body = title, body
			stories = append(stories, story)
			weights = append(weights, float64(strength))
		}
	}
	if err := rows.Err(); err != nil {
		return readingTaste{}, err
	}
	if len(liked) >= readingLeast {
		return readingTaste{like: weightedVector(liked, weights), avoid: storiesVector(skipped), fromReading: true, liked: stories}, nil
	}
	followed, err := s.followedTexts(ctx, uid)
	if err != nil {
		return readingTaste{}, err
	}
	return readingTaste{like: storiesVector(append(liked, followed...)), avoid: storiesVector(skipped)}, nil
}

// followedTexts are the newest stories from the reader's subscriptions.
func (s *Store) followedTexts(ctx context.Context, uid int64) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT e.title,substr(e.body,1,?) FROM entries e
 JOIN subscriptions s ON s.feed_id=e.feed_id AND s.user_id=?
 WHERE e.import_owner IS NULL ORDER BY e.published DESC,e.id DESC LIMIT ?`, profileText*4, uid, followedStories)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var texts []string
	for rows.Next() {
		var title, body string
		if err := rows.Scan(&title, &body); err != nil {
			return nil, err
		}
		texts = append(texts, storyTopicText(title, body))
	}
	return texts, rows.Err()
}

// weightedVector is storiesVector where a saved story counts more than one
// only opened.
func weightedVector(texts []string, weights []float64) termVector {
	v := termVector{}
	total := 0.0
	for i, text := range texts {
		total += weights[i]
		for stem := range topicTerms(text) {
			v[stem] += weights[i]
		}
	}
	if total == 0 {
		return termVector{}
	}
	for stem := range v {
		v[stem] /= total
	}
	return v
}

// tasteScore is how well a source fits a reader's taste, out of 60: what
// they like, less half of what they skip.
func tasteScore(like, avoid, source termVector) float64 {
	return 60 * max(0, cosine(like, source)-cosine(avoid, source)/2)
}
