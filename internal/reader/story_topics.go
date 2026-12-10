// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"unicode"

	"modernc.org/sqlite"
)

const (
	maxStoryTopics = 16
	maxTopicLength = 80
	entryTopics    = `coalesce((SELECT labels FROM story_topics WHERE entry_id=e.id),'[]')`
)

var storyMuted = `(EXISTS (SELECT 1 FROM source_mutes rule WHERE rule.user_id=? AND rule.feed_id=e.feed_id
  AND tidings_story_muted(e.title,json_array(e.body),rule.phrases)) OR (SELECT CASE WHEN m.topics='[]' THEN 0 ELSE
  tidings_story_muted(e.title,` + entryTopics + `,m.topics)
  OR EXISTS (
    SELECT 1 FROM entries peer LEFT JOIN states marker ON marker.entry_id=peer.id AND marker.user_id=?
    WHERE peer.id<>e.id AND peer.id IN (` + relatedStoryIDs + `) AND ` + visibleStoryPeer + `
      AND tidings_story_muted(peer.title,coalesce((SELECT labels FROM story_topics WHERE entry_id=peer.id),'[]'),m.topics)
  ) END FROM (SELECT json_group_array(topic) AS topics FROM muted_topics WHERE user_id=?) m))`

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

func (s *Store) mutedTopics(ctx context.Context, uid int64) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT phrase FROM muted_topics WHERE user_id=? ORDER BY topic", uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var topics []string
	for rows.Next() {
		var topic string
		if err := rows.Scan(&topic); err != nil {
			return nil, err
		}
		topics = append(topics, topic)
	}
	return topics, rows.Err()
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
	if _, err := tx.ExecContext(ctx, "INSERT INTO muted_topics(user_id,topic,phrase) VALUES(?,?,?)", uid, words, phrase); err != nil {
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
		http.Redirect(w, r, "/?view=interests#muted-topics", http.StatusSeeOther)
	}
}
