package reader

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"slices"
	"strconv"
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
	Weight   int
	// Also are the short or full forms of the topic, as the member's own
	// sources spell them out.
	Also []otherForm `json:",omitempty"`
}

func interestWords(text string) string {
	words := strings.FieldsFuncSeq(strings.ToLower(norm.NFC.String(text)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r) && r != '+' && r != '#'
	})
	var normalized strings.Builder
	normalized.Grow(len(text))
	for word := range words {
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

type interestMatch struct {
	Score int    `json:"score"`
	Field string `json:"field"`
	Near  bool   `json:"near,omitempty"`
	// Via is the other form of the interest that the story has, and Short says
	// it is the abbreviation.
	Via      string          `json:"via,omitempty"`
	Short    bool            `json:"short,omitempty"`
	Interest readingInterest `json:"interest"`
}

// via names the form a story has, next to the interest it stands for.
func (m interestMatch) via(interest string) string {
	if m.Short {
		return "“" + m.Via + "”, short for " + interest + ","
	}
	return "“" + m.Via + "”, the full name of " + interest + ","
}

type topicField struct {
	name, text string
	// raw has the capitals text lost.
	raw       string
	weight    int
	positions map[string][]int
}

func storyFields(title string, topics []string, summary, article string) []topicField {
	fields := make([]topicField, 0, len(topics)+3)
	for _, label := range topics {
		fields = append(fields, topicField{name: "publisher topics", text: " " + interestWords(label) + " ", raw: label, weight: 9})
	}
	fields = append(fields, topicField{name: "headline", text: " " + interestWords(title) + " ", raw: title, weight: 8})
	if summary != "" {
		fields = append(fields, topicField{name: "feed text", text: " " + interestWords(summary) + " ", raw: summary, weight: 4})
	}
	if article != "" {
		fields = append(fields, topicField{name: "full story", text: " " + interestWords(article) + " ", raw: article, weight: 4})
	}
	return fields
}

// shortPlural folds the plural of a word of two or three letters, such as "EVs",
// "PCs", "GPUs" and "cars".
func shortPlural(word string) (string, bool) {
	switch word {
	case "cpus", "gpus":
		return word[:3], true
	// Here the s is part of the word, or folding makes a different one.
	case "aids", "aws", "cms", "dns", "gas", "gps", "has", "ios", "its", "lens", "mars", "nas", "news", "ops", "sms", "was", "yes":
		return word, false
	}
	if len(word) != 3 && len(word) != 4 || strings.ContainsFunc(word, func(r rune) bool { return r < 'a' || r > 'z' }) ||
		!strings.HasSuffix(word, "s") || strings.HasSuffix(word, "ss") || strings.HasSuffix(word, "us") || strings.HasSuffix(word, "is") {
		return word, false
	}
	return word[:len(word)-1], true
}

// Fold common English plurals for weaker matches. Keep technical terms and
// other scripts intact. Exact matches retain their higher weight.
func topicWord(word string) string {
	if short, ok := shortPlural(word); ok {
		return short
	}
	if len(word) < 5 || strings.ContainsFunc(word, func(r rune) bool { return r < 'a' || r > 'z' }) {
		return word
	}
	switch {
	case strings.HasSuffix(word, "ies") && len(word) >= 6:
		return strings.TrimSuffix(word, "ies") + "y"
	case strings.HasSuffix(word, "s") && !strings.HasSuffix(word, "ss") &&
		!strings.HasSuffix(word, "us") && !strings.HasSuffix(word, "is"):
		return strings.TrimSuffix(word, "s")
	default:
		return word
	}
}

// A near match requires all terms within a short window. Separate mentions
// spread across an article do not count as a match.
func (f *topicField) match(interest readingInterest) (score int, near bool) {
	if interest.matches(f.text) {
		return f.weight, false
	}
	if interest.Unspaced {
		return 0, false
	}
	words := strings.Fields(interest.Words)
	if len(words) > 4 {
		return 0, false
	}
	if f.positions == nil {
		// Most fields have no match. Check a necessary prefix before building
		// the full positional index. Both "stories" and "story" begin "stor".
		prefix := strings.TrimSuffix(topicWord(words[0]), "y")
		if !strings.Contains(f.text, " "+prefix) {
			return 0, false
		}
		f.positions = make(map[string][]int)
		for pos, word := range strings.Fields(f.text) {
			key := topicWord(word)
			f.positions[key] = append(f.positions[key], pos)
		}
	}
	for i, word := range words {
		words[i] = topicWord(word)
		for _, term := range words[:i] {
			if term == words[i] {
				return 0, false
			}
		}
		if len(f.positions[words[i]]) == 0 {
			return 0, false
		}
	}
	// Try each occurrence of a term as the start of the window.
	for _, word := range words {
		for _, start := range f.positions[word] {
			if f.hasTerms(words, start, start+len(words)+2) {
				return f.weight - 2, true
			}
		}
	}
	return 0, false
}

// matchForm looks for the short and full forms of an interest. They count like
// other words for it, a little less than the interest itself.
func (f *topicField) matchForm(forms []otherForm) (int, otherForm) {
	for _, form := range forms {
		if form.Words == "" {
			if inCapitals(f.raw, form.Shown) {
				return f.weight - 2, form
			}
		} else if score, _ := f.match(readingInterest{Words: form.Words}); score > 0 {
			return f.weight - 2, form
		}
	}
	return 0, otherForm{}
}

func (f *topicField) hasTerms(words []string, start, end int) bool {
	for _, word := range words {
		positions := f.positions[word]
		i, _ := slices.BinarySearch(positions, start)
		if i == len(positions) || positions[i] > end {
			return false
		}
	}
	return true
}

func bestTopicMatch(interests []readingInterest, fields []topicField) interestMatch {
	var best interestMatch
	for _, interest := range interests {
		for i := range fields {
			grade, near := fields[i].match(interest)
			var form otherForm
			if grade == 0 && len(interest.Also) > 0 {
				grade, form = fields[i].matchForm(interest.Also)
			}
			if grade == 0 {
				continue
			}
			grade -= interest.Penalty
			if interest.Learned {
				grade = max(1, grade-3+interest.Weight)
			}
			grade = max(1, grade)
			if grade > best.Score || grade == best.Score &&
				(!interest.Learned && best.Interest.Learned ||
					interest.Learned == best.Interest.Learned && len(interest.Words) > len(best.Interest.Words)) {
				best = interestMatch{Score: grade, Field: fields[i].name, Near: near, Via: form.Shown, Short: form.Shown != "" && form.Words == "", Interest: interest}
			}
		}
	}
	return best
}

func bestInterest(interests []readingInterest, title, summary string) (readingInterest, int) {
	match := bestTopicMatch(interests, storyFields(title, nil, summary, ""))
	return match.Interest, match.Score
}

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("tidings_interest_match", 5,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			var interests []readingInterest
			if err := json.Unmarshal([]byte(args[4].(string)), &interests); err != nil {
				return nil, err
			}
			fields := storyFields(args[0].(string), decodeTopics(args[1].(string)), args[2].(string), args[3].(string))
			match := bestTopicMatch(interests, fields)
			if match.Score == 0 {
				return "", nil
			}
			encoded, err := json.Marshal(match)
			return string(encoded), err
		})
}

const storyTextLimit = 16000

// skipFeedback counts distinct recent stories, never different editions of the
// same story. A single skip is enough to hide a story but does not change the
// order of other interest matches. Each further distinct skip is worth one
// day of recency, capped at two days.
func (s *Store) skipFeedback(ctx context.Context, uid int64, interests []readingInterest, now time.Time) error {
	rows, err := s.DB.QueryContext(ctx, `
SELECT e.title, `+topicsFor(uid)+`, substr(e.body,1,`+strconv.Itoa(storyTextLimit)+`),
       coalesce(substr(c.body,1,`+strconv.Itoa(storyTextLimit)+`),''), `+storyGroupFor(strconv.FormatInt(uid, 10))+`, e.url
FROM states st JOIN entries e ON e.id=st.entry_id
LEFT JOIN article_copies c ON c.entry_id=e.id AND c.user_id=st.user_id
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
		var title, topics, body, article, link string
		var group int64
		if err := rows.Scan(&title, &topics, &body, &article, &group, &link); err != nil {
			return err
		}
		fields := storyFields(title, decodeTopics(topics), body, article)
		for _, interest := range interests {
			matched := false
			for _, field := range fields {
				if interest.matches(field.text) {
					matched = true
					break
				}
			}
			if !matched {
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

// rankedStoryVersions lists the other ranked versions of a recommendation.
const rankedStoryVersions = `(SELECT json_group_array(json_object('id',v.id,'title',v.title,'source',v.source) ORDER BY v.position)
  FROM story_versions v WHERE v.anchor_id=sv.anchor_id AND v.id<>e.id)`

func (s *Store) recommendations(ctx context.Context, uid int64, filter Filter, now time.Time) ([]Entry, error) {
	phrases, err := s.savedInterests(ctx, uid)
	if err != nil {
		return nil, err
	}
	return s.recommendWithProfile(ctx, uid, filter, now, phrases)
}

// interestProfile is what a member saved and what their reading shows.
func (s *Store) interestProfile(ctx context.Context, uid int64, now time.Time, phrases []string) ([]readingInterest, error) {
	interests := readingInterests(phrases)
	learned, err := s.readingHabits(ctx, uid, now)
	if err != nil {
		return nil, err
	}
	explicit := map[string]bool{}
	for _, i := range interests {
		explicit[i.Words] = true
	}
	for _, i := range learned {
		if !explicit[i.Words] {
			interests = append(interests, i)
		}
	}
	known, err := knownAbbreviations(ctx, s.DB, uid)
	if err != nil {
		return nil, err
	}
	for i := range interests {
		interests[i].Also = otherForms(known, interests[i].Words)
	}
	if len(interests) > 0 {
		if err := s.skipFeedback(ctx, uid, interests, now); err != nil {
			return nil, err
		}
	}
	return interests, nil
}

func (s *Store) recommendWithProfile(ctx context.Context, uid int64, filter Filter, now time.Time, phrases []string) ([]Entry, error) {
	interests, err := s.interestProfile(ctx, uid, now, phrases)
	if err != nil || len(interests) == 0 {
		return nil, err
	}
	encoded, err := json.Marshal(interests)
	if err != nil {
		return nil, err
	}
	filter.View = interestView
	where, filterArgs := entryWhere(uid, filter)
	query := `
WITH excluded AS (
  SELECT e.url, ` + storyGroupFor(strconv.FormatInt(uid, 10)) + ` AS anchor_id
  FROM states st JOIN entries e ON e.id=st.entry_id
  LEFT JOIN story_variants v ON v.entry_id=e.id
  WHERE st.user_id=? AND st.skipped=1 AND ` + visible + `
), candidates AS MATERIALIZED (
  SELECT e.id, e.feed_id, e.published, e.url, e.title, f.title AS source, ` + storyGroupFor(strconv.FormatInt(uid, 10)) + ` AS anchor_id,
         tidings_interest_match(e.title,` + topicsFor(uid) + `,substr(e.body,1,` + strconv.Itoa(storyTextLimit) + `),
             coalesce(substr(c.body,1,` + strconv.Itoa(storyTextLimit) + `),''),?) AS match,
         coalesce(visit.opened>=?,0) AS recently_opened
  FROM entries e JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
  LEFT JOIN story_variants v ON v.entry_id=e.id
  LEFT JOIN article_copies c ON c.entry_id=e.id AND c.user_id=?
  LEFT JOIN story_visits visit ON visit.entry_id=e.id AND visit.user_id=?
  WHERE e.published BETWEEN ? AND ? AND coalesce(st.saved,0)=0 AND ` + where + `
    AND e.url NOT IN (SELECT url FROM excluded)
    AND ` + storyGroupFor(strconv.FormatInt(uid, 10)) + ` NOT IN (SELECT anchor_id FROM excluded)
), graded AS (
  SELECT candidates.*, json_extract(nullif(match,''),'$.interest.Words') AS subject,
         published + (json_extract(nullif(match,''),'$.score') - 2*recently_opened)*86400 AS priority
  FROM candidates
), story_versions AS (
  SELECT graded.*,
         row_number() OVER (PARTITION BY anchor_id ORDER BY match<>'' DESC,priority DESC,published DESC,id DESC) AS position
  FROM graded
), matches AS (
  SELECT v.*,
         row_number() OVER (PARTITION BY url ORDER BY priority DESC,published DESC,id DESC) AS link_rank
  FROM story_versions v WHERE v.position=1 AND v.match<>''
), ranked AS (
  SELECT matches.*,
         row_number() OVER (PARTITION BY feed_id ORDER BY priority DESC,published DESC,id DESC) AS source_rank,
         row_number() OVER (PARTITION BY subject ORDER BY priority DESC,published DESC,id DESC) AS topic_rank
  FROM matches WHERE link_rank=1
)
SELECT e.id, e.feed_id, e.title, e.url,
       CASE WHEN length(e.body)>240 THEN substr(e.body,1,240)||'…' ELSE e.body END,
       e.image_url, e.published, f.title,
       coalesce((SELECT t.tag FROM subscription_tags t WHERE t.user_id=? AND t.feed_id=e.feed_id ORDER BY t.position,t.tag LIMIT 1),
                (SELECT t.tag FROM household_tags t WHERE t.feed_id=e.feed_id
                   AND EXISTS(SELECT 1 FROM users WHERE id=? AND group_optin=1) ORDER BY t.position,t.tag LIMIT 1),''),
       ranked.match,` + rankedStoryVersions + `
FROM ranked JOIN entries e ON e.id=ranked.id JOIN feeds f ON f.id=e.feed_id
JOIN story_versions sv ON sv.id=e.id
ORDER BY ranked.priority - (min(3,ranked.source_rank-1)*86400 + min(3,ranked.topic_rank-1)*21600) DESC,
         ranked.priority DESC, e.published DESC, e.id DESC
LIMIT ?`
	args := []any{uid, uid, uid, string(encoded), now.Add(-24 * time.Hour).Unix(), uid, uid, uid, now.AddDate(0, 0, -recommendationDays).Unix(), now.Unix()}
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
		var matched interestMatch
		if err := json.Unmarshal([]byte(match), &matched); err != nil {
			return nil, err
		}
		phrase := "“" + matched.Interest.Phrase + "”"
		switch {
		case matched.Interest.Learned:
			e.RecommendationReason = "Similar to stories you read about " + phrase
		case matched.Via != "":
			e.RecommendationReason = "Matches " + matched.via(phrase) + " in the " + matched.Field
		case matched.Near:
			e.RecommendationReason = "Related to " + phrase + " in the " + matched.Field
		default:
			e.RecommendationReason = "Matches " + phrase + " in the " + matched.Field
		}
		if err := decodeStoryVersions(&e, versions); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}
