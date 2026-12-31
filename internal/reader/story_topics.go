// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"unicode"

	"modernc.org/sqlite"
)

const (
	maxStoryTopics = 16
	maxTopicLength = 80
	// entryTopics are what the publisher says a story is about, or else what
	// Tidings makes of it. topicsFor also knows what a member says.
	entryTopics = `coalesce((SELECT labels FROM story_topics WHERE entry_id=e.id),(SELECT labels FROM guessed_topics WHERE entry_id=e.id),'[]')`
)

// storyMuted says whether a member muted story e. It binds them five times.
var storyMuted = storyMutedBy(` OR (`+seemsMuted("e")+` AND `+notSpared+`)`, ` OR (`+seemsMuted("peer")+` AND `+notSpared+`)`)

// storyNamedMuted leaves out the stories that only seem to be about a muted
// topic.
var storyNamedMuted = storyMutedBy("", "")

func storyMutedBy(own, peer string) string {
	return `(EXISTS (SELECT 1 FROM source_mutes rule WHERE rule.user_id=? AND rule.feed_id=e.feed_id
  AND tidings_story_muted(e.title,json_array(e.body),rule.phrases)) OR (SELECT CASE WHEN m.topics='[]' THEN 0 ELSE
  tidings_topic_muted(e.title,` + mutingTopics("e") + `,e.url,m.topics)` + own + `
  OR EXISTS (
    SELECT 1 FROM entries peer LEFT JOIN states marker ON marker.entry_id=peer.id AND marker.user_id=?
    WHERE peer.id<>e.id AND peer.id IN (` + relatedStoryIDs + `) AND ` + visibleStoryPeer + `
      AND NOT ` + splitFrom("m.uid", "e.id,peer.id") + `
      AND (tidings_topic_muted(peer.title,` + mutingTopics("peer") + `,peer.url,m.topics)` + peer + `)
  ) END FROM (SELECT json_group_array(form.value) AS topics,max(t.user_id) AS uid
    FROM muted_topics t,json_each(json_insert(t.also,'$[#]',t.topic)) form WHERE t.user_id=?) m))`
}

func publisherTopics(item xmlEntry) []string {
	var topics []string
	seen := make(map[string]bool)
	for _, labels := range [][]xmlTopic{item.Categories, item.Subjects} {
		for _, label := range labels {
			value := label.Label
			if strings.TrimSpace(value) == "" {
				value = label.Term
			}
			if strings.TrimSpace(value) == "" {
				value = label.Text
			}
			if strings.Contains(value, "://") {
				continue
			}
			value = strings.Join(strings.FieldsFunc(plainText(value, maxTopicLength), func(r rune) bool {
				return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.In(r, unicode.Cf)
			}), " ")
			key := interestWords(value)
			if key == "" || seen[key] {
				continue
			}
			topics = append(topics, value)
			seen[key] = true
			if len(topics) == maxStoryTopics {
				return topics
			}
		}
	}
	return topics
}

func decodeTopics(labels string) []string {
	var topics []string
	// The schema guarantees an array, and feed ingestion writes strings.
	_ = json.Unmarshal([]byte(labels), &topics)
	return topics
}

func saveStoryTopics(ctx context.Context, tx *sql.Tx, id int64, topics []string) error {
	if len(topics) == 0 {
		_, err := tx.ExecContext(ctx, "DELETE FROM story_topics WHERE entry_id=?", id)
		return err
	}
	labels, err := json.Marshal(topics)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO story_topics(entry_id,labels) VALUES(?,?)
ON CONFLICT(entry_id) DO UPDATE SET labels=excluded.labels`, id, string(labels))
	return err
}

// storyRuleChecks counts calls to tidings_story_muted, so tests can see
// which stories paid for the mute rules.
var storyRuleChecks atomic.Int64

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("tidings_topic_muted", 4,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			storyRuleChecks.Add(1)
			mutes, _ := args[3].(string)
			if mutes == "[]" || mutes == "" {
				return false, nil
			}
			title, _ := args[0].(string)
			topics, _ := args[1].(string)
			link, _ := args[2].(string)
			return topicMuted(title, decodeTopics(topics), link, decodeTopics(mutes)), nil
		})
	sqlite.MustRegisterDeterministicScalarFunction("tidings_story_muted", 3,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			storyRuleChecks.Add(1)
			mutes := args[2].(string)
			if mutes == "[]" {
				return false, nil
			}
			var fields []string
			for _, label := range decodeTopics(args[1].(string)) {
				fields = append(fields, " "+interestWords(label)+" ")
			}
			fields = append(fields, " "+interestWords(args[0].(string))+" ")
			for _, mute := range readingInterests(decodeTopics(mutes)) {
				for _, field := range fields {
					if mute.matches(field) {
						return true, nil
					}
				}
			}
			return false, nil
		})
}

// topicMuted reports whether a muted topic names the story. It looks in the
// publisher's topics, the headline and the sections of the story's link, so
// muting "sports" hides a story filed under bbc.co.uk/sport/cricket or
// labeled "Sport" even when the headline never says so. Words match by
// stem, so "sports" also matches "sport". A mute marked with exactCase is an
// abbreviation, which has to be in capitals.
func topicMuted(title string, topics []string, link string, mutes []string) bool {
	words := make([]string, 0, len(mutes))
	for _, mute := range mutes {
		short, exact := strings.CutPrefix(mute, exactCase)
		if !exact {
			words = append(words, mute)
		} else if inCapitals(title, short) || slices.ContainsFunc(topics, func(label string) bool { return inCapitals(label, short) }) {
			return true
		}
	}
	fields := make([]string, 0, len(topics)+2)
	for _, label := range topics {
		fields = append(fields, " "+stemmedWords(interestWords(label))+" ")
	}
	fields = append(fields, " "+stemmedWords(interestWords(title))+" ")
	if sections := linkSections(link); sections != "" {
		fields = append(fields, " "+stemmedWords(sections)+" ")
	}
	for _, mute := range readingInterests(words) {
		if !mute.Unspaced {
			mute.Words = stemmedWords(mute.Words)
		}
		for _, field := range fields {
			if mute.matches(field) {
				return true
			}
		}
	}
	return false
}

// Words whose last letter is not a plural ending.
var unstemmed = map[string]bool{"aids": true, "mars": true, "news": true, "series": true, "species": true, "means": true, "lens": true, "politics": true, "physics": true, "economics": true}

// stemmedWords stems each word of space-separated text from interestWords.
func stemmedWords(words string) string {
	fields := strings.Fields(words)
	for i, word := range fields {
		if short, ok := shortPlural(word); ok {
			fields[i] = short
		} else if !unstemmed[word] {
			fields[i] = wordStem(word)
		}
	}
	return strings.Join(fields, " ")
}

// linkSections are the section names in a story link's path, such as
// "sport football" from /sport/football/articles/c6ly: short segments of
// letters only, so dates, ids and long headline slugs are left out.
func linkSections(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	var sections []string
	for segment := range strings.SplitSeq(strings.ToLower(u.Path), "/") {
		if segment == "" || len(segment) > 40 || strings.Count(segment, "-") > 2 {
			continue
		}
		if strings.ContainsFunc(segment, func(r rune) bool { return !unicode.IsLetter(r) && r != '-' }) {
			continue
		}
		sections = append(sections, strings.ReplaceAll(segment, "-", " "))
		if len(sections) == 8 {
			break
		}
	}
	return strings.Join(sections, " ")
}

var errMutedTopicLimit = errors.New("You can mute up to 50 topics")

func (s *Store) muteTopic(ctx context.Context, uid int64, words, phrase string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var count int
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT count(*), coalesce(max(topic=?),0) FROM muted_topics WHERE user_id=?", words, uid).Scan(&count, &exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	if count >= maxSavedInterests {
		return errMutedTopicLimit
	}
	known, err := knownAbbreviations(ctx, tx, uid)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO muted_topics(user_id,topic,phrase,also) VALUES(?,?,?,?)", uid, words, phrase, formsJSON(known, words)); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *App) changeMutedTopic(remove bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if scope(r) {
			a.problem(w, r, http.StatusForbidden, "", nil)
			return
		}
		phrase, err := readInterest(r.PostForm["topic"])
		if err != nil {
			a.bad(w, r, err.Error())
			return
		}
		words := interestWords(phrase)
		if words == "" {
			a.bad(w, r, "Enter a topic with letters or numbers")
			return
		}
		uid := current(r).User.ID
		if remove {
			_, err = a.Store.DB.ExecContext(r.Context(), "DELETE FROM muted_topics WHERE user_id=? AND topic=?", uid, words)
		} else {
			err = a.Store.muteTopic(r.Context(), uid, words, phrase)
		}
		if errors.Is(err, errMutedTopicLimit) {
			a.bad(w, r, err.Error())
			return
		}
		if err != nil {
			a.fail(w, r, err)
			return
		}
		http.Redirect(w, r, cmp.Or(readingReturn(r), lookPath+"#muted-topics"), http.StatusSeeOther)
	}
}
