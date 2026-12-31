// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
)

// A muted topic can also hide stories that never name it in the headline. The
// words that give one away are learned from the member's own stories: those
// that name the topic, next to all the others. Every member's are their own.
const (
	giveawayText = 4000
	// giveawayNamed is how many headlines have to name a topic first.
	giveawayNamed = 10
	// giveawayLeast is how many of them a word has to be in, giveawayShare
	// the least part of them, and giveawayLift how many times more common it
	// has to be there than elsewhere.
	giveawayLeast = 3
	giveawayShare = 0.08
	giveawayLift  = 8
	// giveawayPart is how many of all stories with a word have to name the
	// topic. A rare topic would otherwise learn words such as "market", which
	// are a bit more common there and say nothing about it.
	giveawayPart = 0.05
	// giveawayWords is how many a story needs before it is hidden.
	giveawayWords = 3
	giveawaysKept = 200
	// giveawayStories is how many of a member's newest stories are looked
	// through, and giveawaySample how many of those naming a topic are learned
	// from.
	giveawayStories = 20000
	giveawaySample  = 500
	giveawayAgain   = 6 * time.Hour
	// hiddenShown is how many stories the page of hidden ones lists.
	hiddenShown = 200

	hiddenPath = "/interests/hidden"

	notSpared = `NOT EXISTS(SELECT 1 FROM muted_returns back WHERE back.user_id=m.uid AND back.entry_id=e.id)
 AND NOT EXISTS(SELECT 1 FROM states kept WHERE kept.user_id=m.uid AND kept.entry_id=e.id AND kept.saved=1)`
)

// seemsMuted says a story was found to be about a topic member m.uid muted.
func seemsMuted(story string) string {
	return `EXISTS(SELECT 1 FROM muted_guesses g WHERE g.user_id=m.uid AND g.entry_id=` + story + `.id)`
}

var plainWords = func() map[string]bool {
	words := map[string]bool{}
	for _, word := range commonHeadlineWords {
		words[topicWord(word)] = true
	}
	for word := range strings.FieldsSeq("a all an and are as at but by can do for from had has he her his how i if in is it its me my new no not of on one or our out she so the to too two up us was we were who why you") {
		words[word] = true
	}
	return words
}()

// eachClue calls found with each word of a text and each pair of neighbors,
// without plurals. The bytes are only good during the call.
func eachClue(text string, found func(clue []byte, pair bool)) {
	if len(text) > giveawayText {
		text = strings.ToValidUTF8(text[:giveawayText], "")
	}
	var pair []byte
	last := 0
	for word := range strings.FieldsFuncSeq(strings.ToLower(text), notWord) {
		word = topicWord(word)
		if len(word) < 2 || len(word) > 40 || plainWords[word] || !strings.ContainsFunc(word, unicode.IsLetter) {
			pair, last = pair[:0], 0
			continue
		}
		if last > 0 {
			pair = append(append(pair[:0], pair[len(pair)-last:]...), ' ')
		}
		start := len(pair)
		pair = append(pair, word...)
		last = len(word)
		found(pair[start:], false)
		if start > 0 {
			found(pair, true)
		}
	}
}

// clueCount is how many stories of a topic, and how many in all, have a clue.
type clueCount struct{ named, all int }

// learnGiveaways picks the clues that are far more common in stories that name
// a topic, most telling first.
func learnGiveaways(counts map[string]clueCount, named, all int) []string {
	if named < giveawayNamed {
		return nil
	}
	type giveaway struct {
		clue string
		c    clueCount
	}
	var out []giveaway
	for clue, c := range counts {
		if float64(c.named) < max(giveawayLeast, giveawayShare*float64(named)) {
			continue
		}
		within := (float64(c.named) + 0.5) / float64(named+1)
		elsewhere := (float64(c.all-c.named) + 0.5) / float64(all-named+1)
		if within > giveawayLift*elsewhere && float64(c.named) >= giveawayPart*float64(c.all) {
			out = append(out, giveaway{clue, c})
		}
	}
	slices.SortFunc(out, func(a, b giveaway) int {
		return cmp.Or(cmp.Compare(b.c.named, a.c.named), cmp.Compare(a.c.all, b.c.all), cmp.Compare(a.clue, b.clue))
	})
	words := make([]string, 0, giveawaysKept)
	for _, g := range out[:min(len(out), giveawaysKept)] {
		words = append(words, g.clue)
	}
	return words
}

// giveawaysIn are the giveaways a story has, most telling first. A word that is
// part of a longer one there is not counted again.
func giveawaysIn(title, body string, rank map[string]int) []string {
	if len(rank) == 0 {
		return nil
	}
	seen := map[string]bool{}
	add := func(clue []byte, _ bool) {
		if _, ok := rank[string(clue)]; ok {
			seen[string(clue)] = true
		}
	}
	eachClue(title, add)
	eachClue(body, add)
	return telling(seen, rank)
}

// telling orders the giveaways found, leaving out words that are part of a
// longer one.
func telling(seen map[string]bool, rank map[string]int) []string {
	for clue := range seen {
		if first, second, pair := strings.Cut(clue, " "); pair && seen[clue] {
			seen[first], seen[second] = false, false
		}
	}
	var out []string
	for clue, counts := range seen {
		if counts {
			out = append(out, clue)
		}
	}
	slices.SortFunc(out, func(a, b string) int { return cmp.Compare(rank[a], rank[b]) })
	return out
}

func clueRanks(words []string) map[string]int {
	rank := make(map[string]int, len(words))
	for i, word := range words {
		rank[word] = i
	}
	return rank
}

// topicMute is a muted topic as matching uses it.
type topicMute struct {
	topic, also string
	forms       []string
	rank        map[string]int
}

func newTopicMute(topic, also, words string) topicMute {
	return topicMute{topic, also, append([]string{topic}, decodeTopics(also)...), clueRanks(decodeTopics(words))}
}

type topicMutes []topicMute

// hide says whether the topics hide a story that isn't from a followed source.
func (m topicMutes) hide(title, body, link string) bool {
	for _, mute := range m {
		if topicMuted(title, nil, link, mute.forms) || len(giveawaysIn(title, body, mute.rank)) >= giveawayWords {
			return true
		}
	}
	return false
}

func (s *Store) topicMutes(ctx context.Context, uid int64) (topicMutes, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT topic,also,CASE WHEN guess=1 THEN words ELSE '[]' END FROM muted_topics WHERE user_id=?", uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out topicMutes
	for rows.Next() {
		var topic, also, words string
		if err := rows.Scan(&topic, &also, &words); err != nil {
			return nil, err
		}
		out = append(out, newTopicMute(topic, also, words))
	}
	return out, rows.Err()
}

// learnMutes brings abbreviations and giveaways up to date for every member who
// can use them.
func (a *App) learnMutes(ctx context.Context, now time.Time) error {
	if err := a.readAbbreviations(ctx); err != nil {
		return err
	}
	rows, err := a.Store.DB.QueryContext(ctx, "SELECT id FROM users WHERE suspended=0 AND join_nonce IS NULL ORDER BY id")
	if err != nil {
		return err
	}
	var members []int64
	for rows.Next() {
		var uid int64
		if err := rows.Scan(&uid); err != nil {
			_ = rows.Close()
			return err
		}
		members = append(members, uid)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, uid := range members {
		if err := a.Store.learnAbbreviations(ctx, uid); err != nil {
			return err
		}
		if err := a.Store.learnGuesses(ctx, uid, now); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// visibleStories are a member's newest stories with where to learn from.
const visibleStories = `SELECT e.id FROM entries e WHERE e.feed_id IN (` + followedFeeds + `) AND (e.import_owner IS NULL OR e.import_owner=?) AND e.id<=? ORDER BY e.id DESC LIMIT ?`

// learnGuesses learns what gives away each topic a member turned that on for,
// if it is time to, and finds the stories that have enough of it.
func (s *Store) learnGuesses(ctx context.Context, uid int64, now time.Time) error {
	rows, err := s.DB.QueryContext(ctx, "SELECT topic,also FROM muted_topics WHERE user_id=? AND guess=1 AND (learned=0 OR learned<? OR learned>?) ORDER BY topic", uid, now.Add(-giveawayAgain).Unix(), now.Unix())
	if err != nil {
		return err
	}
	var mutes []topicMute
	for rows.Next() {
		var topic, also string
		if err := rows.Scan(&topic, &also); err != nil {
			_ = rows.Close()
			return err
		}
		mutes = append(mutes, newTopicMute(topic, also, "[]"))
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || len(mutes) == 0 {
		return err
	}
	var newest int64
	if err := s.DB.QueryRowContext(ctx, "SELECT coalesce(max(id),0) FROM entries").Scan(&newest); err != nil {
		return err
	}
	pool := []any{uid, uid, uid, newest, giveawayStories}

	// First, which stories name each topic. This needs no text.
	type story struct{ named, sampled []bool }
	stories := map[int64]*story{}
	named := make([]int, len(mutes))
	rows, err = s.DB.QueryContext(ctx, `SELECT e.id,e.title,e.url,`+mutingTopics("e")+` FROM (SELECT ? AS uid) m,entries e WHERE e.id IN (`+visibleStories+`) ORDER BY e.id DESC`, append([]any{uid}, pool...)...)
	if err != nil {
		return err
	}
	var sample []int64
	for rows.Next() {
		var id int64
		var title, link, labels string
		if err := rows.Scan(&id, &title, &link, &labels); err != nil {
			_ = rows.Close()
			return err
		}
		one := &story{}
		stories[id] = one
		topics := decodeTopics(labels)
		for i, mute := range mutes {
			if !topicMuted(title, topics, link, mute.forms) {
				continue
			}
			if one.named == nil {
				one.named, one.sampled = make([]bool, len(mutes)), make([]bool, len(mutes))
				sample = append(sample, id)
			}
			named[i]++
			one.named[i], one.sampled[i] = true, named[i] <= giveawaySample
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}

	// Then the words of those stories, by topic and by how many sources use them.
	type use struct {
		clueCount
		feed int64
		// more says a second source uses it too. What one site puts under all
		// its stories says nothing about the topic.
		more bool
	}
	uses := make([]map[string]*use, len(mutes))
	for i := range uses {
		uses[i] = map[string]*use{}
	}
	read := func(query string, args []any, each func(id, feed int64, clues map[string]bool) error) error {
		rows, err := s.DB.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		clues := map[string]bool{}
		for rows.Next() {
			var id, feed int64
			var title, body string
			if err := rows.Scan(&id, &feed, &title, &body); err != nil {
				return err
			}
			clear(clues)
			add := func(clue []byte, _ bool) {
				if !clues[string(clue)] {
					clues[string(clue)] = true
				}
			}
			eachClue(title, add)
			eachClue(body, add)
			if err := each(id, feed, clues); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	picked, err := json.Marshal(sample)
	if err != nil {
		return err
	}
	const text = "SELECT e.id,e.feed_id,e.title,substr(e.body,1,?) FROM entries e WHERE e.id IN ("
	enough := slices.ContainsFunc(named, func(n int) bool { return n >= giveawayNamed })
	if enough {
		err = read(text+"SELECT value FROM json_each(?))", []any{giveawayText, string(picked)}, func(id, feed int64, clues map[string]bool) error {
			for i, sampled := range stories[id].sampled {
				if !sampled || named[i] < giveawayNamed {
					continue
				}
				for clue := range clues {
					u := uses[i][clue]
					if u == nil {
						u = &use{feed: feed}
						uses[i][clue] = u
					}
					u.named++
					u.all++
					u.more = u.more || u.feed != feed
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	wanted := map[string][]int{}
	for i := range uses {
		for clue, u := range uses[i] {
			if u.named < giveawayLeast || !u.more {
				delete(uses[i], clue)
			} else {
				wanted[clue] = append(wanted[clue], i)
			}
		}
	}

	// Then how common those are everywhere else.
	all := make([]int, len(mutes))
	for _, one := range stories {
		for i := range mutes {
			if one.named == nil || !one.named[i] || one.sampled[i] {
				all[i]++
			}
		}
	}
	has := map[int64][]string{}
	if len(wanted) > 0 {
		err = read(text+visibleStories+")", append([]any{giveawayText}, pool...), func(id, _ int64, clues map[string]bool) error {
			one := stories[id]
			if one == nil {
				return nil
			}
			for clue := range clues {
				topics := wanted[clue]
				if len(topics) == 0 {
					continue
				}
				has[id] = append(has[id], clue)
				for _, i := range topics {
					if one.named == nil || !one.named[i] {
						uses[i][clue].all++
					}
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	for i, mute := range mutes {
		counts := make(map[string]clueCount, len(uses[i]))
		for clue, u := range uses[i] {
			counts[clue] = u.clueCount
		}
		words := learnGiveaways(counts, min(named[i], giveawaySample), all[i])
		mute.rank = clueRanks(words)
		found := map[int64][]string{}
		for id, clues := range has {
			if one := stories[id]; one.named != nil && one.named[i] {
				continue
			}
			seen := map[string]bool{}
			for _, clue := range clues {
				if _, ok := mute.rank[clue]; ok {
					seen[clue] = true
				}
			}
			if clues = telling(seen, mute.rank); len(clues) >= giveawayWords {
				found[id] = clues
			}
		}
		if err := s.keepGuesses(ctx, uid, mute, words, named[i], newest, found, now); err != nil {
			return err
		}
	}
	return nil
}

// keepGuesses replaces what is known about one topic, unless the member changed
// it in the meantime. Stories that came in since are judged too.
func (s *Store) keepGuesses(ctx context.Context, uid int64, mute topicMute, words []string, named int, newest int64, found map[int64][]string, now time.Time) error {
	encoded, err := json.Marshal(append([]string{}, words...))
	if err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.ExecContext(ctx, "UPDATE muted_topics SET words=?,named=?,learned=? WHERE user_id=? AND topic=? AND guess=1 AND also=?", string(encoded), named, now.Unix(), uid, mute.topic, mute.also)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM muted_guesses WHERE user_id=? AND topic=?", uid, mute.topic); err != nil {
		return err
	}
	for id, clues := range found {
		if err := saveGuessed(ctx, tx, uid, mute.topic, id, clues); err != nil {
			return err
		}
	}
	late, err := storiesToGuess(ctx, tx, uid, "e.id>? AND e.feed_id IN ("+followedFeeds+") AND (e.import_owner IS NULL OR e.import_owner=?)", newest, uid, uid, uid)
	if err != nil {
		return err
	}
	for _, story := range late {
		if err := story.guess(ctx, tx, uid, mute); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func saveGuessed(ctx context.Context, tx *sql.Tx, uid int64, topic string, id int64, clues []string) error {
	words, err := json.Marshal(clues[:min(len(clues), 5)])
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO muted_guesses(user_id,topic,entry_id,words) SELECT ?,?,id,? FROM entries WHERE id=?", uid, topic, string(words), id)
	return err
}

type storyToGuess struct {
	id                int64
	title, body, link string
	topics            []string
}

func (g storyToGuess) guess(ctx context.Context, tx *sql.Tx, uid int64, mute topicMute) error {
	clues := giveawaysIn(g.title, g.body, mute.rank)
	if len(clues) < giveawayWords || topicMuted(g.title, g.topics, g.link, mute.forms) {
		return nil
	}
	return saveGuessed(ctx, tx, uid, mute.topic, g.id, clues)
}

func storiesToGuess(ctx context.Context, tx *sql.Tx, uid int64, where string, args ...any) ([]storyToGuess, error) {
	rows, err := tx.QueryContext(ctx, `SELECT e.id,e.title,substr(e.body,1,?),e.url,`+mutingTopics("e")+` FROM (SELECT ? AS uid) m,entries e WHERE `+where, append([]any{giveawayText, uid}, args...)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []storyToGuess
	for rows.Next() {
		var g storyToGuess
		var labels string
		if err := rows.Scan(&g.id, &g.title, &g.body, &g.link, &labels); err != nil {
			return nil, err
		}
		g.topics = decodeTopics(labels)
		out = append(out, g)
	}
	return out, rows.Err()
}

// guessNewStories judges a source's new stories as they come in, so that none
// shows up first and disappears later.
func guessNewStories(ctx context.Context, tx *sql.Tx, feed int64, stories []followCandidate) error {
	if len(stories) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.user_id,t.topic,t.also,t.words FROM muted_topics t JOIN users u ON u.id=t.user_id
 WHERE t.guess=1 AND t.words<>'[]' AND (EXISTS(SELECT 1 FROM subscriptions WHERE user_id=u.id AND feed_id=?)
  OR u.group_optin=1 AND EXISTS(SELECT 1 FROM group_feeds WHERE feed_id=?)) ORDER BY t.user_id`, feed, feed)
	if err != nil {
		return err
	}
	mutes := map[int64][]topicMute{}
	for rows.Next() {
		var uid int64
		var topic, also, words string
		if err := rows.Scan(&uid, &topic, &also, &words); err != nil {
			_ = rows.Close()
			return err
		}
		mutes[uid] = append(mutes[uid], newTopicMute(topic, also, words))
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || len(mutes) == 0 {
		return err
	}
	ids := make([]int64, len(stories))
	for i, story := range stories {
		ids[i] = story.id
	}
	picked, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	for uid, topics := range mutes {
		fresh, err := storiesToGuess(ctx, tx, uid, "e.id IN (SELECT value FROM json_each(?))", string(picked))
		if err != nil {
			return err
		}
		for _, story := range fresh {
			for _, mute := range topics {
				if err := story.guess(ctx, tx, uid, mute); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// mutedTopic is a muted topic as the page lists it.
type mutedTopic struct {
	Phrase string
	// Also is its short or full form, if the member's sources spell one out.
	Also []string
	// Guess is the member's switch, Learned says it was looked into, Named how
	// many headlines name the topic and Hidden how many stories it hides.
	Guess, Learned bool
	Named, Hidden  int
}

func (t mutedTopic) TooFew() bool { return t.Named < giveawayNamed }
func (t mutedTopic) Needed() int  { return giveawayNamed }

// hiddenWhere picks the stories that are hidden only because they seem to be
// about a muted topic. It binds the member ten times.
var hiddenWhere = visible + ` AND EXISTS(SELECT 1 FROM muted_guesses g WHERE g.user_id=? AND g.entry_id=e.id)
 AND coalesce(st.skipped,0)=0 AND coalesce(st.saved,0)=0 AND NOT ` + storyNamedMuted + ` AND NOT ` + keywordMuted + ` AND NOT ` + outsideSourceKeeps

func hiddenArgs(uid int64, first ...any) []any {
	args := first
	for range 10 {
		args = append(args, uid)
	}
	return args
}

const notReturned = ` AND NOT EXISTS(SELECT 1 FROM muted_returns back WHERE back.user_id=st0.uid AND back.entry_id=e.id)`

func (s *Store) mutedTopicList(ctx context.Context, uid int64) ([]mutedTopic, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT topic,phrase,also,guess,learned>0,named FROM muted_topics WHERE user_id=? ORDER BY topic", uid)
	if err != nil {
		return nil, err
	}
	var out []mutedTopic
	at := map[string]int{}
	guessing := false
	for rows.Next() {
		var t mutedTopic
		var topic, also string
		if err := rows.Scan(&topic, &t.Phrase, &also, &t.Guess, &t.Learned, &t.Named); err != nil {
			_ = rows.Close()
			return nil, err
		}
		for _, form := range decodeTopics(also) {
			t.Also = append(t.Also, strings.TrimPrefix(form, exactCase))
		}
		at[topic] = len(out)
		guessing = guessing || t.Guess
		out = append(out, t)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || !guessing {
		return out, err
	}
	rows, err = s.DB.QueryContext(ctx, `SELECT g.topic,count(*) FROM (SELECT ? AS uid) st0,muted_guesses g JOIN entries e ON e.id=g.entry_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=g.user_id
 WHERE g.user_id=st0.uid AND `+hiddenWhere+notReturned+` GROUP BY g.topic`, hiddenArgs(uid, uid)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var topic string
		var n int
		if err := rows.Scan(&topic, &n); err != nil {
			return nil, err
		}
		if i, ok := at[topic]; ok {
			out[i].Hidden = n
		}
	}
	return out, rows.Err()
}

// hiddenStory is a story a member doesn't see, and why.
type hiddenStory struct {
	ID, Published         int64
	Title, Source, Reason string
}

type hiddenStories struct {
	Hidden, Returned []hiddenStory
	// More says there are more hidden than the page lists.
	More bool
}

func (s *Store) hiddenList(ctx context.Context, uid int64) (*hiddenStories, error) {
	var out hiddenStories
	for _, returned := range []bool{false, true} {
		which := notReturned
		if returned {
			which = strings.Replace(notReturned, "AND NOT EXISTS", "AND EXISTS", 1)
		}
		rows, err := s.DB.QueryContext(ctx, `SELECT e.id,e.published,e.title,f.title,(SELECT json_group_array(json_object('Phrase',t.phrase,'Words',json(why.words)) ORDER BY t.topic)
  FROM muted_guesses why JOIN muted_topics t ON t.user_id=why.user_id AND t.topic=why.topic WHERE why.user_id=st0.uid AND why.entry_id=e.id)
 FROM (SELECT ? AS uid) st0,entries e JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
 WHERE e.id IN (SELECT entry_id FROM muted_guesses WHERE user_id=?) AND `+hiddenWhere+which+` ORDER BY e.published DESC,e.id DESC LIMIT ?`, append(hiddenArgs(uid, uid, uid, uid), hiddenShown+1)...)
		if err != nil {
			return nil, err
		}
		var list []hiddenStory
		for rows.Next() {
			var h hiddenStory
			var why string
			if err := rows.Scan(&h.ID, &h.Published, &h.Title, &h.Source, &why); err != nil {
				_ = rows.Close()
				return nil, err
			}
			var reasons []struct {
				Phrase string
				Words  []string
			}
			if err := json.Unmarshal([]byte(why), &reasons); err != nil {
				_ = rows.Close()
				return nil, err
			}
			parts := make([]string, len(reasons))
			for i, r := range reasons {
				for j, word := range r.Words {
					r.Words[j] = "“" + word + "”"
				}
				parts[i] = "Seems to be about “" + r.Phrase + "”. It mentions " + listWords(r.Words) + "."
			}
			h.Reason = strings.Join(parts, " ")
			list = append(list, h)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
		out.More = out.More || len(list) > hiddenShown
		list = list[:min(len(list), hiddenShown)]
		if returned {
			out.Returned = list
		} else {
			out.Hidden = list
		}
	}
	return &out, nil
}

// returnStory brings a hidden story back for good, or hides it again, together
// with the other versions the member sees with it.
func (s *Store) returnStory(ctx context.Context, uid, id int64, back bool) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM muted_guesses g JOIN entries e ON e.id=g.entry_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=g.user_id
 WHERE g.user_id=? AND e.id=? AND `+visible+`)`, uid, id, uid, uid).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return sql.ErrNoRows
	}
	versions := `SELECT peer.id FROM entries e JOIN entries peer ON peer.id=e.id OR peer.id IN (` + relatedStoryIDs + `) AND NOT ` + splitFrom("?", "e.id,peer.id") + ` WHERE e.id=?`
	if back {
		_, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO muted_returns(user_id,entry_id) SELECT ?,id FROM ("+versions+")", uid, uid, id)
	} else {
		_, err = tx.ExecContext(ctx, "DELETE FROM muted_returns WHERE user_id=? AND entry_id IN ("+versions+")", uid, uid, id)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// setMuteGuess serves POST /interests/mute/guess. It says whether a muted topic
// also hides stories that only seem to be about it.
func (a *App) setMuteGuess(w http.ResponseWriter, r *http.Request) {
	if scope(r) {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	phrase, err := readInterest(r.PostForm["topic"])
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	choice := r.PostForm["guess"]
	if len(choice) != 1 || choice[0] != "on" && choice[0] != "off" {
		a.bad(w, r, "Say whether to hide those stories.")
		return
	}
	on := choice[0] == "on"
	err = a.Store.setMuteGuess(r.Context(), current(r).User.ID, interestWords(phrase), on)
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	said := "mute-named"
	if on {
		said = "mute-guess"
		a.StartMuteWork()
	}
	http.Redirect(w, r, lookPath+"?notice="+said+"#muted-topics", http.StatusSeeOther)
}

func (s *Store) setMuteGuess(ctx context.Context, uid int64, topic string, on bool) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var was bool
	if err := tx.QueryRowContext(ctx, "SELECT guess FROM muted_topics WHERE user_id=? AND topic=?", uid, topic).Scan(&was); err != nil || was == on {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE muted_topics SET guess=?,words='[]',named=0,learned=0 WHERE user_id=? AND topic=?", on, uid, topic); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM muted_guesses WHERE user_id=? AND topic=?", uid, topic); err != nil {
		return err
	}
	return tx.Commit()
}

// hiddenPage serves GET /interests/hidden.
func (a *App) hiddenPage(w http.ResponseWriter, r *http.Request) {
	list, err := a.Store.hiddenList(r.Context(), current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	a.render(w, r, page{Title: "Stories hidden by topic", Kind: "hidden-stories", Notice: notice(r), HiddenStories: list}, http.StatusOK)
}

// changeHidden serves POST /interests/hidden/{id}/show and /hide.
func (a *App) changeHidden(back bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r)
		if err != nil {
			a.problem(w, r, http.StatusNotFound, "", nil)
			return
		}
		switch err := a.Store.returnStory(r.Context(), current(r).User.ID, id, back); {
		case errors.Is(err, sql.ErrNoRows):
			a.problem(w, r, http.StatusNotFound, "", nil)
			return
		case err != nil:
			a.fail(w, r, err)
			return
		}
		said := "hidden-shown"
		if !back {
			said = "hidden-again"
		}
		http.Redirect(w, r, hiddenPath+"?notice="+said, http.StatusSeeOther)
	}
}
