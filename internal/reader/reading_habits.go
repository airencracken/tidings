package reader

import (
	"cmp"
	"context"
	"slices"
	"strconv"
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
	if err = recordReading(ctx, tx, uid, id, readingOpened, true, now); err != nil {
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

var commonHeadlineWords = strings.Fields("article articles blog blogs daily episode episodes guide guides headline headlines newsletter podcast posts roundup stories story uncategorized update updates video videos weekly about across after again against almost along also among another around before being between could doing even every first from great have here into just last latest like make more most must news next only other over part same says should some such than that their them then there these they thing this those through today under until very want week what when where which while will with work world would your")

// Preserve adjacency. A stop word between terms must
// not invent a phrase such as "landscape gardening" from unrelated words.
func habitWords(title string) []string {
	var words []string
	var prev string
	for word := range strings.FieldsSeq(interestWords(title)) {
		n := utf8.RuneCountInString(word)
		if n < 4 || n > 32 || !strings.ContainsFunc(word, unicode.IsLetter) || slices.Contains(commonHeadlineWords, word) {
			prev = ""
			continue
		}
		words = append(words, word)
		if prev != "" && prev != word {
			words = append(words, prev+" "+word)
		}
		prev = word
	}
	return words
}

func (s *Store) readingHabits(ctx context.Context, uid int64, now time.Time) ([]readingInterest, error) {
	since := now.AddDate(0, 0, -recommendationDays).Unix()
	rows, err := s.DB.QueryContext(ctx, `
WITH visits AS MATERIALIZED (
  SELECT entry_id,opened FROM story_visits WHERE user_id=? AND opened BETWEEN ? AND ?
), signals AS (
  SELECT entry_id,opened FROM visits
  UNION ALL
  SELECT st.entry_id,e.published FROM states st JOIN entries e ON e.id=st.entry_id
  WHERE st.user_id=? AND st.saved=1 AND e.published BETWEEN ? AND ?
    AND NOT EXISTS(SELECT 1 FROM visits WHERE entry_id=st.entry_id)
)
SELECT e.title,e.url,`+storyGroupFor(strconv.FormatInt(uid, 10))+`,`+topicsFor(uid)+`,
       1 + coalesce(st.read,0) + 2*coalesce(st.saved,0) AS strength
FROM signals visit JOIN entries e ON e.id=visit.entry_id
LEFT JOIN states st ON st.user_id=? AND st.entry_id=e.id
LEFT JOIN story_variants v ON v.entry_id=e.id
WHERE coalesce(st.skipped,0)=0 AND `+visible+` AND NOT `+storyMuted+`
  AND NOT `+outsideSourceKeeps+`
  AND NOT `+storyVersionHasState("marker.skipped=1")+`
ORDER BY strength DESC,visit.opened DESC,e.id DESC LIMIT 200`,
		uid, since, now.Unix(), uid, since, now.Unix(), uid, uid, uid,
		uid, uid, uid, uid, uid, uid, uid, uid, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type signal struct {
		phrase          string
		count, strength int
	}
	terms := map[string]signal{}
	anchors, links := map[int64]bool{}, map[string]bool{}
	for rows.Next() {
		var anchor int64
		var title, address, labels string
		var strength int
		if err := rows.Scan(&title, &address, &anchor, &labels, &strength); err != nil {
			return nil, err
		}
		if anchors[anchor] || links[address] {
			continue
		}
		anchors[anchor], links[address] = true, true
		// A story counts once per topic even when both fields mention it.
		seen := map[string]bool{}
		for i, phrases := range [][]string{decodeTopics(labels), habitWords(title)} {
			for _, phrase := range phrases {
				normalized := interestWords(phrase)
				key := topicWord(normalized)
				if key == "" || seen[key] || slices.Contains(commonHeadlineWords, normalized) {
					continue
				}
				seen[key] = true
				term := terms[key]
				term.phrase = phrase
				term.count++
				// Repeated publisher labels are stronger than headline terms.
				term.strength += strength + (1 - i)
				terms[key] = term
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Learn a repeated phrase as a unit. Keep an individual word only
	// when other stories also support it independently.
	covered := map[string]bool{}
	for key, term := range terms {
		if term.count < 2 || !strings.Contains(key, " ") {
			continue
		}
		for part := range strings.FieldsSeq(key) {
			k := topicWord(part)
			if terms[k].count == term.count {
				covered[k] = true
			}
		}
	}
	var learned []signal
	for key, term := range terms {
		if term.count >= 2 && !covered[key] {
			learned = append(learned, term)
		}
	}
	slices.SortFunc(learned, func(a, b signal) int {
		if order := cmp.Compare(b.strength, a.strength); order != 0 {
			return order
		}
		return cmp.Compare(a.phrase, b.phrase)
	})
	var interests []readingInterest
	for _, term := range learned[:min(len(learned), 12)] {
		interest := readingInterests([]string{term.phrase})[0]
		interest.Learned = true
		interest.Weight = min(2, (term.strength-2)/3)
		interests = append(interests, interest)
	}
	return interests, nil
}
