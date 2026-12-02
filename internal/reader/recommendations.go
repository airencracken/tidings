package reader

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
	"modernc.org/sqlite"
)

const (
	interestView        = "interests"
	recommendationLimit = 12
	recommendationDays  = 30
)

type readingInterest struct {
	Phrase   string
	Words    string
	Unspaced bool
	Penalty  int
	Learned  bool
}

func interestWords(text string) string {
	words := strings.FieldsFunc(strings.ToLower(norm.NFC.String(text)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r) && r != '+' && r != '#'
	})
	var normalized strings.Builder
	for _, word := range words {
		// Keep suffixes such as C++ and C#, and accept hashtags as words.
		word = strings.TrimLeft(word, "+#")
		if word == "" {
			continue
		}
		if normalized.Len() != 0 {
			normalized.WriteByte(' ')
		}
		normalized.WriteString(word)
	}
	return normalized.String()
}

func readingInterests(phrases []string) []readingInterest {
	interests := make([]readingInterest, 0, len(phrases))
	for _, phrase := range phrases {
		words := interestWords(phrase)
		if words == "" {
			continue
		}
		unspaced := !strings.ContainsFunc(words, func(r rune) bool {
			return !unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Thai)
		})
		interests = append(interests, readingInterest{Phrase: phrase, Words: words, Unspaced: unspaced})
	}
	return interests
}

func (i readingInterest) matches(text string) bool {
	if i.Unspaced {
		return strings.Contains(text, i.Words)
	}
	return strings.Contains(text, " "+i.Words+" ")
}

func bestInterest(interests []readingInterest, title, summary string) (readingInterest, int) {
	headline := " " + interestWords(title) + " "
	body := " " + interestWords(summary) + " "
	var best readingInterest
	var score int
	for _, interest := range interests {
		var grade int
		switch {
		case interest.matches(headline):
			grade = 8
		case interest.matches(body):
			grade = 4
		default:
			continue
		}
		grade -= interest.Penalty
		if interest.Learned {
			grade -= 2
		}
		if grade > score || grade == score && len(interest.Words) > len(best.Words) {
			best, score = interest, grade
		}
	}
	return best, score
}

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("tidings_interest_match", 3,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			var interests []readingInterest
			if err := json.Unmarshal([]byte(args[2].(string)), &interests); err != nil {
				return nil, err
			}
			interest, grade := bestInterest(interests, args[0].(string), args[1].(string))
			if grade == 0 {
				return "", nil
			}
			if interest.Learned {
				return fmt.Sprintf("%d:learned:%s", grade, interest.Phrase), nil
			}
			return fmt.Sprintf("%d:explicit:%s", grade, interest.Phrase), nil
		})
}

// skipFeedback counts distinct recent stories, never different editions of the
// same story. A single skip is enough to hide a story but does not change the
// order of other interest matches. Each further distinct skip is worth one
// day of recency, capped at two days.
func (s *Store) skipFeedback(ctx context.Context, uid int64, interests []readingInterest, now time.Time) error {
	rows, err := s.DB.QueryContext(ctx, `
SELECT e.title, substr(e.body,1,4096), coalesce(v.anchor_id,e.id), e.url
FROM states st JOIN entries e ON e.id=st.entry_id
LEFT JOIN story_variants v ON v.entry_id=e.id
WHERE st.user_id=? AND st.skipped=1 AND e.published BETWEEN ? AND ? AND `+visible+` ORDER BY e.id`,
		uid, now.AddDate(0, 0, -recommendationDays).Unix(), now.Unix(), uid, uid)
	if err != nil {
		return err
	}
	defer rows.Close()
	seen := make(map[string]map[int64]bool)
	links := make(map[string]map[string]bool)
	for rows.Next() {
		var title, body, link string
		var group int64
		if err := rows.Scan(&title, &body, &group, &link); err != nil {
			return err
		}
		headline, summary := " "+interestWords(title)+" ", " "+interestWords(body)+" "
		for _, interest := range interests {
			if !interest.matches(headline) && !interest.matches(summary) {
				continue
			}
			if seen[interest.Words] == nil {
				seen[interest.Words], links[interest.Words] = map[int64]bool{}, map[string]bool{}
			}
			if !links[interest.Words][link] {
				seen[interest.Words][group] = true
			}
			links[interest.Words][link] = true
		}
	}
	for i := range interests {
		interests[i].Penalty = min(2, max(0, len(seen[interests[i].Words])-1))
	}
	return rows.Err()
}

func (s *Store) recommendations(ctx context.Context, uid int64, filter Filter, now time.Time) ([]Entry, error) {
	phrases, err := s.savedInterests(ctx, uid)
	if err != nil {
		return nil, err
	}
	interests := readingInterests(phrases)
	learned, sources, err := s.readingHabits(ctx, uid, now, len(interests) == 0)
	if err != nil {
		return nil, err
	}
	interests = append(interests, learned...)
	if len(interests) == 0 && len(sources) == 0 {
		return nil, nil
	}
	if err := s.skipFeedback(ctx, uid, interests, now); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(interests)
	if err != nil {
		return nil, err
	}
	sourceWeights, err := json.Marshal(sources)
	if err != nil {
		return nil, err
	}
	filter.View = interestView
	where, filterArgs := entryWhere(uid, filter)
	query := `
WITH excluded AS (
  SELECT e.url, coalesce(v.anchor_id,e.id) AS anchor_id
  FROM states st JOIN entries e ON e.id=st.entry_id
  LEFT JOIN story_variants v ON v.entry_id=e.id
  WHERE st.user_id=? AND st.skipped=1 AND ` + visible + `
  UNION
  SELECT e.url, coalesce(v.anchor_id,e.id) AS anchor_id
  FROM story_visits visit JOIN entries e ON e.id=visit.entry_id
  LEFT JOIN story_variants v ON v.entry_id=e.id
  WHERE visit.user_id=? AND ` + visible + `
), candidates AS MATERIALIZED (
  SELECT e.id, e.feed_id, e.published, e.url, e.title, f.title AS source, coalesce(v.anchor_id,e.id) AS anchor_id,
         coalesce(json_extract(?, '$."'||e.feed_id||'"'),0) AS familiarity,
         tidings_interest_match(e.title,substr(e.body,1,4096),?) AS match
  FROM entries e JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
  LEFT JOIN story_variants v ON v.entry_id=e.id
  WHERE e.published BETWEEN ? AND ? AND coalesce(st.saved,0)=0 AND ` + where + `
    AND e.url NOT IN (SELECT url FROM excluded)
    AND coalesce(v.anchor_id,e.id) NOT IN (SELECT anchor_id FROM excluded)
), available AS (
  SELECT id,feed_id,published,url,title,source,anchor_id,familiarity,
    CASE WHEN match<>'' THEN match WHEN familiarity>0 THEN '2:source' ELSE '' END AS match
  FROM candidates
), graded AS (
  SELECT available.*, substr(match,1,1) > '4' AS headline,
         published + (CAST(substr(match,1,1) AS INTEGER)*4 + min(3,max(0,familiarity)))*21600 AS priority
  FROM available
), story_versions AS (
  SELECT graded.*,
         row_number() OVER (PARTITION BY anchor_id ORDER BY match<>'' DESC, headline DESC, priority DESC, published DESC, id DESC) AS position
  FROM graded
), matches AS (
  SELECT v.*,
         row_number() OVER (PARTITION BY url ORDER BY headline DESC, priority DESC, published DESC, id DESC) AS link_rank
  FROM story_versions v WHERE v.position=1 AND v.match<>''
), ranked AS (
  SELECT matches.*,
         row_number() OVER (PARTITION BY feed_id,headline ORDER BY priority DESC,published DESC,id DESC) AS source_rank
  FROM matches WHERE link_rank=1
)
SELECT e.id, e.feed_id, e.title, e.url,
       CASE WHEN length(e.body)>240 THEN substr(e.body,1,240)||'…' ELSE e.body END,
       e.image_url, e.published, f.title,
       coalesce((SELECT t.tag FROM subscription_tags t WHERE t.user_id=? AND t.feed_id=e.feed_id ORDER BY t.position,t.tag LIMIT 1),
                (SELECT t.tag FROM household_tags t WHERE t.feed_id=e.feed_id
                   AND EXISTS(SELECT 1 FROM users WHERE id=? AND group_optin=1) ORDER BY t.position,t.tag LIMIT 1),''),
       ranked.match,` + otherStoryVersions + `
FROM ranked JOIN entries e ON e.id=ranked.id JOIN feeds f ON f.id=e.feed_id
JOIN story_versions sv ON sv.id=e.id
ORDER BY ranked.headline DESC, ranked.source_rank, ranked.priority DESC, e.published DESC, e.id DESC
LIMIT ?`
	args := []any{uid, uid, uid, uid, uid, uid, string(sourceWeights), string(encoded), uid, now.AddDate(0, 0, -recommendationDays).Unix(), now.Unix()}
	args = append(args, filterArgs...)
	args = append(args, uid, uid, recommendationLimit)
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []Entry
	for rows.Next() {
		var e Entry
		var versions, match string
		if err := rows.Scan(&e.ID, &e.FeedID, &e.Title, &e.URL, &e.Body, &e.ImageURL, &e.Published, &e.Source, &e.Category, &match, &versions); err != nil {
			return nil, err
		}
		where := "summary"
		if match[0] > '4' {
			where = "headline"
		}
		switch {
		case match[2:] == "source":
			e.RecommendationReason = "From a source you’ve been reading"
		case strings.HasPrefix(match[2:], "learned:"):
			e.RecommendationReason = "Similar to stories you read about “" + strings.TrimPrefix(match[2:], "learned:") + "”"
		default:
			e.RecommendationReason = "Matches “" + strings.TrimPrefix(match[2:], "explicit:") + "” in the " + where
		}
		if err := decodeStoryVersions(&e, versions); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}
