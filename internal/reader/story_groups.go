// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	storyRepeatWindow      = int64(3 * 24 * time.Hour / time.Second)
	recentSourceStories    = 256
	recentPublisherStories = 2000
	backfillStories        = 4000
)

// storyStackShown is how many other versions a grouped story card lists
// before the rest fold away under "N more".
const storyStackShown = 3

// versionsBeyond counts the versions a card folds away.
func versionsBeyond(versions []StoryVersion) int {
	return max(len(versions)-storyStackShown, 0)
}

// storyCoverage labels a grouped card: how many publishers covered the
// story, or, when one publisher put out every version, how many there are.
func storyCoverage(e Entry) string {
	sources := map[string]bool{e.Source: true}
	for _, v := range e.OtherVersions {
		sources[v.Source] = true
	}
	if len(sources) > 1 {
		return fmt.Sprintf("%d sources", len(sources))
	}
	return fmt.Sprintf("%d versions", len(e.OtherVersions)+1)
}

// StoryVersion identifies another entry in the same story by its original ID.
type StoryVersion struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Source string `json:"source"`
}

type repeatCandidate struct {
	id, feed, published, anchor int64
	members                     int
	url, title, body            string
	terms, qualifiers           map[string]bool
	stems, bodyStems            map[string]bool
}

func storyTerms(title string) (words, qualifiers map[string]bool) {
	words, qualifiers = map[string]bool{}, map[string]bool{}
	for _, word := range strings.FieldsFunc(strings.ToLower(title), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	}) {
		switch word {
		case "a", "an", "and", "as", "at", "by", "for", "from", "in", "is", "it", "of", "on", "or", "the", "to", "with":
			continue
		case "no", "not", "never", "without":
			qualifiers[word] = true
			continue
		}
		if strings.IndexFunc(word, unicode.IsNumber) >= 0 {
			qualifiers[word] = true
			continue
		}
		words[word] = true
	}
	return words, qualifiers
}

func repeatURL(raw string) string {
	address, err := WebURL(raw)
	if err != nil {
		return ""
	}
	address = CleanArticleURL(address)
	u, _ := url.Parse(address)
	if strings.Trim(u.Path, "/") == "" && u.RawQuery == "" {
		return ""
	}
	return address
}

func likelyRepeat(a, b repeatCandidate) bool {
	if a.published < b.published || uint64(a.published)-uint64(b.published) > uint64(storyRepeatWindow) {
		return false
	}
	if a.url != "" && a.url == b.url {
		return true
	}
	if !maps.Equal(a.qualifiers, b.qualifiers) {
		return false
	}
	overlap := 0
	for word := range a.terms {
		if b.terms[word] {
			overlap++
		}
	}
	mostWords := max(len(a.terms), len(b.terms))
	if a.feed == b.feed && ((overlap >= 4 && overlap == mostWords) || (overlap >= 5 && overlap*5 >= mostWords*4) ||
		(overlap >= 3 && overlap*5 >= mostWords*3 && len(a.body) >= 200 && a.body == b.body)) {
		return true
	}
	return (overlap >= 5 && overlap == mostWords) || (overlap >= 6 && overlap*5 >= mostWords*4) ||
		(overlap >= 2 && sharedStoryPassage(a, b))
}

// Publishers word one story differently, and so does one publisher across a
// live page, a report and an update, so a pair also counts when the stories
// share enough rare words: a name or a place in
// both says more than "Trump" or "court". With a feed summary on both
// sides, headline and summary are weighed together; without, the headline
// alone must carry more of the evidence. See storyRarity.
const (
	weightedStoryMatch    = 0.5
	weightedStoryWords    = 2
	weightedHeadlineMatch = 0.5
	weightedHeadlineWords = 4
	// A story may join a group through a member it matches, if it is also
	// at least this close to the group's first story, so a group cannot
	// drift from one story to the next.
	looseStoryMatch = 0.3
)

// sameStory is likelyRepeat plus the weighted match across feeds.
func sameStory(a, b repeatCandidate, rarity storyRarity) bool {
	return likelyRepeat(a, b) || rareWordMatch(a, b, rarity, false)
}

// nearStory is the looser test against a group's first story.
func nearStory(a, b repeatCandidate, rarity storyRarity) bool {
	return likelyRepeat(a, b) || rareWordMatch(a, b, rarity, true)
}

// rareWordMatch compares stories from different feeds by rare words.
func rareWordMatch(a, b repeatCandidate, rarity storyRarity, loose bool) bool {
	if a.published < b.published || uint64(a.published)-uint64(b.published) > uint64(storyRepeatWindow) {
		return false
	}
	compatible, oneSided := compatibleQualifiers(a.qualifiers, b.qualifiers)
	if !compatible {
		return false
	}
	similarity, shared := rarity.headlines.headlineSimilarity(a.stems, b.stems)
	if len(a.bodyStems) >= summaryWords && len(b.bodyStems) >= summaryWords {
		similarity = rarity.storySimilarity(a.stems, a.bodyStems, b.stems, b.bodyStems)
		if loose {
			return shared >= weightedStoryWords && similarity >= looseStoryMatch
		}
		return shared >= weightedStoryWords && similarity >= weightedStoryMatch
	}
	// Without summaries, a number only one headline mentions (a year, a
	// count) is too likely to mark a different story.
	if oneSided {
		return false
	}
	if loose {
		return shared >= weightedStoryWords && similarity >= looseStoryMatch
	}
	return shared >= weightedHeadlineWords && similarity >= weightedHeadlineMatch
}

// Words in most of one feed's summaries are that feed's boilerplate, such as
// "The post appeared first on" or a standing disclaimer, not evidence.
const (
	boilerplateStories = 3
	boilerplateShare   = 0.5
)

// dropSummaryBoilerplate removes each feed's boilerplate words from its
// stories' summaries, once the sample holds enough of that feed's stories
// to tell.
func dropSummaryBoilerplate(stories []repeatCandidate) {
	perFeed := map[int64]int{}
	counts := map[int64]map[string]int{}
	for _, story := range stories {
		perFeed[story.feed]++
		if counts[story.feed] == nil {
			counts[story.feed] = map[string]int{}
		}
		for stem := range story.bodyStems {
			counts[story.feed][stem]++
		}
	}
	for i := range stories {
		n := perFeed[stories[i].feed]
		if n < boilerplateStories {
			continue
		}
		for stem := range stories[i].bodyStems {
			if float64(counts[stories[i].feed][stem]) >= boilerplateShare*float64(n) {
				delete(stories[i].bodyStems, stem)
			}
		}
	}
}

// ordered calls match with the newer story first, as likelyRepeat expects.
func ordered(match func(a, b repeatCandidate, rarity storyRarity) bool, x, y repeatCandidate, rarity storyRarity) bool {
	if x.published < y.published {
		return match(y, x, rarity)
	}
	return match(x, y, rarity)
}

// baseNumber is a headline number without its scale suffix, when the rest
// is all digits: "2b" and "2bn" are 2, but "12th" and "2027" stay as they
// are. Headlines also spell the scale out ("$2 billion") or misspell it, so
// numbers are compared without it.
func baseNumber(word string) string {
	digits := strings.TrimRightFunc(word, unicode.IsLetter)
	if suffix := word[len(digits):]; digits != "" && len(suffix) <= 2 && amountScales[suffix] != "" && strings.Trim(digits, "0123456789") == "" {
		return digits
	}
	return word
}

// compatibleQualifiers lets reports differ in numbers they mention, as long
// as they share one when both mention any ("$200M" and "$200m worth", "$2B"
// and "$2 billion"), but a headline that denies something never matches one
// that does not. oneSided reports a number in only one headline, which
// needs more evidence.
func compatibleQualifiers(a, b map[string]bool) (compatible, oneSided bool) {
	numbers := func(set map[string]bool) (out []string) {
		for word := range set {
			if strings.IndexFunc(word, unicode.IsNumber) >= 0 {
				out = append(out, baseNumber(word))
			}
		}
		return out
	}
	for _, negation := range []string{"no", "not", "never", "without"} {
		if a[negation] != b[negation] {
			return false, false
		}
	}
	left, right := numbers(a), numbers(b)
	if len(left) == 0 || len(right) == 0 {
		return true, len(left) != len(right)
	}
	for _, number := range left {
		if slices.Contains(right, number) {
			return true, false
		}
	}
	return false, false
}

// Look for an intact excerpt that contains supporting details from both
// headlines. This discounts generic passages shared by unrelated articles.
func sharedStoryPassage(a, b repeatCandidate) bool {
	if len(a.body) < 65 || len(b.body) < 65 {
		return false
	}
	const passageWords = 10
	left, right := strings.Fields(a.body), " "+b.body+" "
	for start := 0; start+passageWords <= len(left); start++ {
		passage := left[start : start+passageWords]
		var first string
		for _, word := range passage {
			if !a.terms[word] || !b.terms[word] {
				continue
			}
			if first != "" && word != first {
				if strings.Contains(right, " "+strings.Join(passage, " ")+" ") {
					return true
				}
				break
			}
			first = word
		}
	}
	return false
}

// A version matches its group's first story (the anchor), or matches another
// member strongly while still being near the anchor, so overlapping
// headlines cannot chain unrelated stories together. A refresh only adds
// matches involving its own feed, while an upgrade revisits the bounded
// recent shelf across feeds.
func matchStoryVersions(ctx context.Context, tx *sql.Tx, feedID int64, sample string, args ...any) error {
	rows, err := tx.QueryContext(ctx, `SELECT recent.id,recent.feed_id,recent.published,recent.title,recent.url,recent.body,
  coalesce(v.anchor_id,0),EXISTS(SELECT 1 FROM story_variants member WHERE member.anchor_id=recent.id)
  FROM (`+sample+`) recent LEFT JOIN story_variants v ON v.entry_id=recent.id
  ORDER BY recent.published,recent.id`, args...)
	if err != nil {
		return err
	}
	var stories []repeatCandidate
	for rows.Next() {
		var e repeatCandidate
		if err := rows.Scan(&e.id, &e.feed, &e.published, &e.title, &e.url, &e.body, &e.anchor, &e.members); err != nil {
			rows.Close()
			return err
		}
		stories = append(stories, e)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Rarity counts every story in the sample, grouped or not, so a word
	// common on the shelf weighs little whichever stories carry it.
	headlines, bodies := make([]map[string]bool, len(stories)), make([]map[string]bool, len(stories))
	for i := range stories {
		stories[i].stems = headlineStems(stories[i].title)
		stories[i].bodyStems = headlineStems(stories[i].body)
	}
	dropSummaryBoilerplate(stories)
	for i := range stories {
		headlines[i], bodies[i] = stories[i].stems, stories[i].bodyStems
	}
	rarity := storyRarity{headlines: newStemRarity(headlines), bodies: newStemRarity(bodies)}
	var anchors []repeatCandidate
	members := map[int][]repeatCandidate{}
	anchorIndex := map[int64]int{}
	byLink := map[string][]int{}
	byTerm := map[string][]int{}
	byStem := map[string][]int{}
	votes, stemVotes := map[int]int{}, map[int]int{}
	addAnchor := func(story repeatCandidate) {
		index := len(anchors)
		anchors = append(anchors, story)
		anchorIndex[story.id] = index
		if story.url != "" {
			byLink[story.url] = append(byLink[story.url], index)
		}
		for word := range story.terms {
			byTerm[word] = append(byTerm[word], index)
		}
		for stem := range story.stems {
			byStem[stem] = append(byStem[stem], index)
		}
	}
	for i := range stories {
		story := &stories[i]
		story.url = repeatURL(story.url)
		story.terms, story.qualifiers = storyTerms(story.title)
		story.body = strings.Join(strings.FieldsFunc(strings.ToLower(story.body), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
		}), " ")
		if story.anchor == 0 && story.members != 0 {
			addAnchor(*story)
		}
	}
	// Versions grouped earlier can vouch for newcomers too.
	joinGroup := func(index int, story repeatCandidate) {
		members[index] = append(members[index], story)
		for stem := range story.stems {
			byStem[stem] = append(byStem[stem], index)
		}
	}
	for _, story := range stories {
		if index, ok := anchorIndex[story.anchor]; ok && story.anchor != 0 {
			joinGroup(index, story)
		}
	}
	for _, story := range stories {
		if story.anchor != 0 || story.members != 0 {
			continue
		}
		best := -1
		canMatch := func(index int) bool {
			anchor := anchors[index]
			if feedID != 0 && story.feed != feedID && anchor.feed != feedID {
				return false
			}
			if ordered(sameStory, story, anchor, rarity) {
				return true
			}
			if len(members[index]) == 0 || !ordered(nearStory, story, anchor, rarity) {
				return false
			}
			for _, member := range members[index] {
				if ordered(sameStory, story, member, rarity) {
					return true
				}
			}
			return false
		}
		for _, index := range byLink[story.url] {
			if canMatch(index) {
				best = index
			}
		}
		if best < 0 {
			clear(votes)
			clear(stemVotes)
			for word := range story.terms {
				for _, index := range byTerm[word] {
					votes[index]++
				}
			}
			for stem := range story.stems {
				for _, index := range byStem[stem] {
					stemVotes[index]++
				}
			}
			for index, overlap := range stemVotes {
				votes[index] = max(votes[index], overlap)
			}
			for index, overlap := range votes {
				if overlap >= 2 && index > best && canMatch(index) {
					best = index
				}
			}
		}
		if best >= 0 {
			if _, err := tx.ExecContext(ctx, "INSERT INTO story_variants(entry_id,anchor_id) VALUES(?,?)", story.id, anchors[best].id); err != nil {
				return err
			}
			joinGroup(best, story)
			continue
		}
		addAnchor(story)
	}
	return nil
}

const storySample = `SELECT id,feed_id,published,title,url,substr(body,1,1000) AS body FROM entries WHERE import_owner IS NULL`
const newestStoryIDs = `SELECT id FROM entries WHERE import_owner IS NULL ORDER BY published DESC,id DESC LIMIT ?`

func regroupRecentStories(ctx context.Context, tx *sql.Tx) error {
	// Preserve any older group that straddles the backfill boundary.
	_, err := tx.ExecContext(ctx, `WITH sample AS MATERIALIZED (`+newestStoryIDs+`)
DELETE FROM story_variants WHERE anchor_id IN sample AND anchor_id NOT IN (
  SELECT anchor_id FROM story_variants WHERE entry_id NOT IN sample
)`, backfillStories)
	if err != nil {
		return err
	}
	return matchStoryVersions(ctx, tx, 0, storySample+` AND id IN (`+newestStoryIDs+`)`, backfillStories)
}

func recentStoryGroups(ctx context.Context, tx *sql.Tx, feedID int64) error {
	return matchStoryVersions(ctx, tx, feedID, `WITH local AS MATERIALIZED (
  SELECT id,published FROM entries WHERE feed_id=? AND import_owner IS NULL ORDER BY published DESC,id DESC LIMIT ?
), nearby AS (
  SELECT id FROM entries WHERE import_owner IS NULL AND feed_id<>?
  AND published BETWEEN (SELECT min(published) FROM local)-? AND (SELECT max(published) FROM local)+?
  ORDER BY published DESC,id DESC LIMIT ?
), sample AS MATERIALIZED (SELECT id FROM local UNION ALL SELECT id FROM nearby)
`+storySample+` AND id IN (SELECT id FROM sample UNION SELECT anchor_id FROM story_variants WHERE entry_id IN sample)`,
		feedID, recentSourceStories, feedID, storyRepeatWindow, storyRepeatWindow, recentPublisherStories)
}

// storyVersionPeers selects the other versions of the candidate story
// (alias cand) that pass the shelf's filters. It names its own tables e, f
// and st so the shelf's WHERE clause applies to the peers unchanged; inside
// it those aliases shadow the outer query's. Pagination cursors belong to
// representatives, so they do not apply to peers. Only stories that have
// versions do any work here, so the cost no longer grows with every story
// group the household has collected.
func storyVersionPeers(uid int64, f Filter) (string, []any) {
	f.CursorID = 0
	where, args := entryWhere(uid, f)
	return ` FROM entries e JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
  WHERE e.id<>cand.id AND e.id IN (` + candidateVersionIDs + `) AND ` + where, append([]any{uid}, args...)
}

// newerStoryVersion finds a peer that would represent the story instead:
// the newest version that passes the filters leads its group.
func newerStoryVersion(peers string) string {
	return `SELECT 1` + peers + ` AND (e.published,e.id)>(cand.published,cand.id)`
}

// otherStoryVersions lists the peers, newest first.
func otherStoryVersions(peers string) string {
	return `(SELECT json_group_array(json_object('id',e.id,'title',e.title,'source',f.title) ORDER BY e.published DESC,e.id DESC)` + peers + `)`
}

const candidateAnchor = `coalesce((SELECT anchor_id FROM story_variants v WHERE v.entry_id=cand.id),cand.id)`
const candidateVersionIDs = `SELECT ` + candidateAnchor + ` UNION ALL SELECT entry_id FROM story_variants WHERE anchor_id=` + candidateAnchor

const storyAnchor = `coalesce((SELECT anchor_id FROM story_variants v WHERE v.entry_id=e.id),e.id)`
const relatedStoryIDs = `SELECT ` + storyAnchor + ` UNION ALL SELECT entry_id FROM story_variants WHERE anchor_id=` + storyAnchor

var visibleStoryPeer = strings.NewReplacer("e.", "peer.", "st.", "marker.").Replace(visible)

func storyVersionHasState(condition string) string {
	return `EXISTS (SELECT 1 FROM states marker JOIN entries peer ON peer.id=marker.entry_id
 WHERE marker.user_id=? AND ` + condition + ` AND peer.id<>e.id AND peer.id IN (` + relatedStoryIDs + `) AND ` + visibleStoryPeer + `)`
}

func withoutHandledStoryVersions(where string, args []any, uid int64, unread bool) (string, []any) {
	condition := `marker.skipped=1`
	if unread {
		condition = `(marker.skipped=1 OR marker.read=1)`
	}
	return where + ` AND NOT ` + storyVersionHasState(condition), append(args, uid, uid, uid)
}

func markStoryVersionsUnread(ctx context.Context, tx *sql.Tx, uid, id int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE states SET read=0 WHERE user_id=? AND read=1 AND entry_id IN (
 SELECT peer.id FROM entries e JOIN entries peer ON peer.id IN (`+relatedStoryIDs+`)
 JOIN states marker ON marker.entry_id=peer.id AND marker.user_id=?
 WHERE e.id=? AND `+visibleStoryPeer+`)`, uid, uid, id, uid, uid)
	return err
}

func decodeStoryVersions(entry *Entry, raw string) error {
	if raw == "[]" {
		return nil
	}
	return json.Unmarshal([]byte(raw), &entry.OtherVersions)
}

func markStoryVersionsRead(ctx context.Context, tx *sql.Tx, uid int64, ids []int64) error {
	picked, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `WITH picked AS (
  SELECT value AS id FROM json_each(?)
), anchors AS (
  SELECT coalesce(v.anchor_id,p.id) AS id
  FROM picked p LEFT JOIN story_variants v ON v.entry_id=p.id
  WHERE v.entry_id IS NOT NULL OR EXISTS(SELECT 1 FROM story_variants member WHERE member.anchor_id=p.id)
), versions AS (
  SELECT id FROM anchors UNION
  SELECT v.entry_id FROM story_variants v JOIN anchors a ON a.id=v.anchor_id
)
INSERT INTO states(user_id,entry_id,read)
SELECT ?,e.id,1 FROM versions v JOIN entries e ON e.id=v.id
LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
WHERE e.id NOT IN (SELECT id FROM picked) AND coalesce(st.skipped,0)=0 AND (`+visible+` OR coalesce(st.saved,0)=1)
ON CONFLICT(user_id,entry_id) DO UPDATE SET read=1`, string(picked), uid, uid, uid, uid)
	return err
}
