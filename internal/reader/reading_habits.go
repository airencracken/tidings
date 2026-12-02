package reader

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

func (s *Store) recordStoryVisit(ctx context.Context, uid, id int64, now time.Time) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT INTO story_visits(user_id,entry_id,opened)
SELECT ?,e.id,? FROM entries e LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
WHERE e.id=? AND (`+visible+` OR coalesce(st.saved,0)=1)
ON CONFLICT(user_id,entry_id) DO UPDATE SET opened=excluded.opened
WHERE story_visits.opened < excluded.opened-3600`, uid, now.Unix(), uid, id, uid, uid)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM story_visits WHERE user_id=? AND
(opened<? OR entry_id IN (SELECT entry_id FROM story_visits WHERE user_id=? ORDER BY opened DESC,entry_id DESC LIMIT -1 OFFSET 200))`,
		uid, now.AddDate(0, 0, -recommendationDays).Unix(), uid)
	if err != nil {
		return err
	}
	return tx.Commit()
}

var commonHeadlineWords = strings.Fields("about across after again against almost along also among another around before being between could doing even every first from great have here into just last latest like make more most must news next only other over part same says should some such than that their them then there these they thing this those through today under until very want week what when where which while will with work world would your")

func habitWords(title string) []string {
	var words []string
	for word := range strings.FieldsSeq(interestWords(title)) {
		n := utf8.RuneCountInString(word)
		if n < 4 || n > 32 || !strings.ContainsFunc(word, unicode.IsLetter) || slices.Contains(commonHeadlineWords, word) || slices.Contains(words, word) {
			continue
		}
		words = append(words, word)
	}
	return words
}

func (s *Store) readingHabits(ctx context.Context, uid int64, now time.Time, useMarkers bool) ([]readingInterest, map[int64]int, error) {
	since := now.AddDate(0, 0, -recommendationDays).Unix()
	rows, err := s.DB.QueryContext(ctx, `
WITH visits AS MATERIALIZED (
  SELECT entry_id,opened FROM story_visits WHERE user_id=? AND opened BETWEEN ? AND ?
), signals AS (
  SELECT entry_id,opened FROM visits
  UNION ALL
  SELECT st.entry_id,e.published FROM states st JOIN entries e ON e.id=st.entry_id
  WHERE ? AND st.user_id=? AND (st.read=1 OR st.saved=1) AND st.skipped=0
    AND e.published BETWEEN ? AND ? AND NOT EXISTS(SELECT 1 FROM visits)
)
SELECT e.feed_id,e.title,e.url,coalesce(v.anchor_id,e.id),
       coalesce(st.skipped,0)
FROM signals visit JOIN entries e ON e.id=visit.entry_id
LEFT JOIN states st ON st.user_id=? AND st.entry_id=e.id
LEFT JOIN story_variants v ON v.entry_id=e.id
WHERE `+visible+`
ORDER BY visit.opened DESC,e.id DESC LIMIT 200`,
		uid, since, now.Unix(), useMarkers, uid, since, now.Unix(), uid, uid, uid)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	terms, sources := map[string]int{}, map[int64]int{}
	anchors, links := map[int64]bool{}, map[string]bool{}
	for rows.Next() {
		var feed, anchor int64
		var title, address string
		var skipped bool
		if err := rows.Scan(&feed, &title, &address, &anchor, &skipped); err != nil {
			return nil, nil, err
		}
		if anchors[anchor] || links[address] {
			continue
		}
		anchors[anchor], links[address] = true, true
		if skipped {
			sources[feed]--
			continue
		}
		sources[feed]++
		for _, word := range habitWords(title) {
			terms[word]++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	var phrases []string
	for term, count := range terms {
		if count >= 2 {
			phrases = append(phrases, term)
		}
	}
	slices.SortFunc(phrases, func(a, b string) int {
		if count := cmp.Compare(terms[b], terms[a]); count != 0 {
			return count
		}
		return cmp.Compare(a, b)
	})
	interests := readingInterests(phrases[:min(len(phrases), 12)])
	for i := range interests {
		interests[i].Learned = true
	}
	return interests, sources, nil
}
