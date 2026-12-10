// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"modernc.org/sqlite"
)

// Muted words hide stories whose title, and optionally feed summary,
// contains a word or phrase a member chose, everywhere or only in chosen
// sources and groups. Matching ignores case and works on whole words, with
// word boundaries from Unicode letter, mark and number classes; phrases in
// scripts written without spaces match anywhere in the text.
const (
	maxMutedKeywords    = 50
	maxMutedKeywordLen  = 60
	maxMutedKeywordWord = 6
	maxMutedScopes      = 50
	maxMutedCount       = 100
)

// keywordApplies says whether muted keyword k applies to story e's source.
const keywordApplies = `(k.everywhere=1 OR EXISTS(SELECT 1 FROM muted_keyword_scopes sc WHERE sc.keyword_id=k.id AND (sc.feed_id=e.feed_id
 OR (sc.group_id IS NOT NULL AND EXISTS(SELECT 1 FROM feed_groups kg WHERE kg.id=sc.group_id AND (
  (kg.tag='' AND EXISTS(SELECT 1 FROM feed_group_members km WHERE km.group_id=kg.id AND km.feed_id=e.feed_id))
  OR (kg.tag<>'' AND kg.user_id IS NOT NULL AND EXISTS(SELECT 1 FROM subscription_tags kt WHERE kt.user_id=kg.user_id AND kt.feed_id=e.feed_id AND kt.tag=kg.tag))
  OR (kg.tag<>'' AND kg.user_id IS NULL AND EXISTS(SELECT 1 FROM household_tags kt WHERE kt.feed_id=e.feed_id AND kt.tag=kg.tag))))))))`

// keywordMuted is true when one of the member's muted words hides story e.
// It binds the member once.
const keywordMuted = `coalesce((SELECT tidings_keywords_muted(e.title,e.body,json_group_array(json_array(k.words,k.in_summary)))
 FROM muted_keywords k WHERE k.user_id=? AND ` + keywordApplies + `),0)`

// keywordChecks counts calls to tidings_keywords_muted for tests.
var keywordChecks atomic.Int64

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("tidings_keywords_muted", 3,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			keywordChecks.Add(1)
			rules, _ := args[2].(string)
			if rules == "" || rules == "[]" {
				return false, nil
			}
			title, _ := args[0].(string)
			body, _ := args[1].(string)
			return keywordsMute(title, body, rules), nil
		})
}

type keywordRule struct {
	match   readingInterest
	summary bool
}

// keywordRuleCache keeps the last few decoded rule lists, since one shelf
// query checks many stories against the same member's rules.
var keywordRuleCache struct {
	sync.Mutex
	rules map[string][]keywordRule
}

func decodeKeywordRules(rules string) []keywordRule {
	keywordRuleCache.Lock()
	defer keywordRuleCache.Unlock()
	if decoded, ok := keywordRuleCache.rules[rules]; ok {
		return decoded
	}
	var list [][2]any
	var decoded []keywordRule
	if json.Unmarshal([]byte(rules), &list) == nil {
		for _, rule := range list {
			words, _ := rule[0].(string)
			if words == "" {
				continue
			}
			summary, _ := rule[1].(float64)
			decoded = append(decoded, keywordRule{keywordMatcher(words), summary == 1})
		}
	}
	if keywordRuleCache.rules == nil || len(keywordRuleCache.rules) >= 64 {
		keywordRuleCache.rules = map[string][]keywordRule{}
	}
	keywordRuleCache.rules[rules] = decoded
	return decoded
}

// keywordsMute applies a JSON list of [words, in_summary] rules to a story.
func keywordsMute(title, body, rules string) bool {
	list := decodeKeywordRules(rules)
	if len(list) == 0 {
		return false
	}
	titleField := " " + interestWords(title) + " "
	bodyField := ""
	for _, rule := range list {
		if rule.match.matches(titleField) {
			return true
		}
		if rule.summary {
			if bodyField == "" {
				bodyField = " " + interestWords(body) + " "
			}
			if rule.match.matches(bodyField) {
				return true
			}
		}
	}
	return false
}

// keywordMatcher matches normalised words as a whole-word phrase, or
// anywhere for scripts written without spaces.
func keywordMatcher(words string) readingInterest {
	unspaced := !strings.ContainsFunc(words, func(r rune) bool {
		return !unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Thai)
	})
	return readingInterest{Phrase: words, Words: words, Unspaced: unspaced}
}

// mutedKeyword is one muted word or phrase.
type mutedKeyword struct {
	ID         int64
	Phrase     string
	InSummary  bool
	Everywhere bool
	Scopes     []string
}

var (
	errMutedKeyword      = errors.New("enter a word or phrase of up to 60 characters and 6 words")
	errMutedKeywordLimit = errors.New("you can mute up to 50 words or phrases")
	errMutedKeywordTwice = errors.New("you have already muted that word or phrase")
	errMutedScope        = errors.New("choose at least one of your sources or groups, or mute it everywhere")
)

// cleanMutedKeyword checks a phrase and returns it trimmed with its
// normalised words.
func cleanMutedKeyword(raw string) (string, string, error) {
	phrase := strings.Join(strings.Fields(raw), " ")
	if !utf8.ValidString(phrase) || phrase == "" || utf8.RuneCountInString(phrase) > maxMutedKeywordLen || strings.ContainsFunc(phrase, unicode.IsControl) {
		return "", "", errMutedKeyword
	}
	words := interestWords(phrase)
	if words == "" || len(strings.Fields(words)) > maxMutedKeywordWord {
		return "", "", errMutedKeyword
	}
	return phrase, words, nil
}

func (s *Store) mutedKeywords(ctx context.Context, uid int64) ([]mutedKeyword, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT k.id,k.phrase,k.in_summary,k.everywhere,
 coalesce((SELECT json_group_array(name) FROM (SELECT coalesce(f.title,g.name) AS name FROM muted_keyword_scopes sc
  LEFT JOIN feeds f ON f.id=sc.feed_id LEFT JOIN feed_groups g ON g.id=sc.group_id WHERE sc.keyword_id=k.id ORDER BY sc.group_id IS NULL,name)),'[]')
 FROM muted_keywords k WHERE k.user_id=? ORDER BY k.phrase COLLATE NOCASE,k.id`, uid)
	if err != nil {
		return nil, err
	}
	var list []mutedKeyword
	for rows.Next() {
		var k mutedKeyword
		var scopes string
		if err := rows.Scan(&k.ID, &k.Phrase, &k.InSummary, &k.Everywhere, &scopes); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		_ = json.Unmarshal([]byte(scopes), &k.Scopes)
		list = append(list, k)
	}
	return list, errors.Join(rows.Err(), rows.Close())
}

// addMutedKeyword stores a muted phrase with its scope. Sources must be ones
// the member follows or household sources they read; groups must be theirs
// or household groups they read.
func (s *Store) addMutedKeyword(ctx context.Context, uid int64, raw string, inSummary, everywhere bool, feeds, groups []int64) error {
	phrase, words, err := cleanMutedKeyword(raw)
	if err != nil {
		return err
	}
	if !everywhere && len(feeds)+len(groups) == 0 || len(feeds)+len(groups) > maxMutedScopes {
		return errMutedScope
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var count int
	var twice bool
	if err := tx.QueryRowContext(ctx, `SELECT count(*),coalesce(max(words=?),0) FROM muted_keywords WHERE user_id=?`, words, uid).Scan(&count, &twice); err != nil {
		return err
	}
	if twice {
		return errMutedKeywordTwice
	}
	if count >= maxMutedKeywords {
		return errMutedKeywordLimit
	}
	var id int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO muted_keywords(user_id,phrase,words,in_summary,everywhere) VALUES(?,?,?,?,?) RETURNING id`, uid, phrase, words, inSummary, everywhere).Scan(&id); err != nil {
		return err
	}
	if !everywhere {
		for _, feed := range feeds {
			var ok bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM subscriptions WHERE user_id=?1 AND feed_id=?2)
 OR EXISTS(SELECT 1 FROM group_feeds g JOIN users u ON u.id=?1 WHERE g.feed_id=?2 AND u.group_optin=1)`, uid, feed).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return errMutedScope
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO muted_keyword_scopes(keyword_id,feed_id) VALUES(?,?)`, id, feed); err != nil {
				return err
			}
		}
		for _, group := range groups {
			var ok bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM feed_groups g JOIN users u ON u.id=? WHERE g.id=? AND (g.user_id=u.id OR (g.user_id IS NULL AND u.group_optin=1)))`, uid, group).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return errMutedScope
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO muted_keyword_scopes(keyword_id,group_id) VALUES(?,?)`, id, group); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (s *Store) removeMutedKeyword(ctx context.Context, uid, id int64) error {
	result, err := s.DB.ExecContext(ctx, `DELETE FROM muted_keywords WHERE id=? AND user_id=?`, id, uid)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, sql.ErrNoRows)
	}
	return nil
}

// mutesApply reports whether muted words hide stories on a shelf.
func mutesApply(f Filter) bool {
	switch f.View {
	case storySearchView, "saved", "skipped", sourceReviewView, interestView:
		return false
	}
	return true
}

// mutedCount counts, up to maxMutedCount, the stories a member's muted
// words hid among those a shelf page covers: from the oldest story shown
// (or the whole shelf when it has no more pages) up to the newest shown on
// a later page. It returns 0 at once for members without muted words.
func (s *Store) mutedCount(ctx context.Context, uid int64, f Filter, entries []Entry, more bool) (int, error) {
	if !mutesApply(f) || f.Muted {
		return 0, nil
	}
	var has bool
	if err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM muted_keywords WHERE user_id=?)`, uid).Scan(&has); err != nil || !has {
		return 0, err
	}
	scope := Filter{View: f.View, Tag: f.Tag, FeedID: f.FeedID, GroupID: f.GroupID, Muted: true}
	if more && len(entries) > 0 {
		scope.Since = entries[len(entries)-1].Published
	}
	if (f.Page > 0 || f.CursorID > 0) && len(entries) > 0 {
		scope.Until = entries[0].Published + 1
	}
	where, args := entryWhere(uid, scope)
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT 1 FROM entries e LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=? WHERE `+where+` LIMIT ?)`,
		append(append([]any{uid}, args...), maxMutedCount)...).Scan(&n)
	return n, err
}

// mutedLink is the shelf showing the stories muted words hid.
func mutedLink(f Filter) string {
	q := url.Values{"view": {f.View}, "muted": {"1"}}
	if f.Tag != "" {
		q.Set("tag", f.Tag)
	}
	if f.GroupID > 0 {
		q.Set("group", strconv.FormatInt(f.GroupID, 10))
	}
	if f.FeedID > 0 {
		q.Set("feed", strconv.FormatInt(f.FeedID, 10))
	}
	return "/?" + q.Encode()
}

// mutesPage is what the muted words page shows.
type mutesPage struct {
	Keywords []mutedKeyword
	Feeds    []Feed
	Groups   []FeedGroup
	Full     bool
}

func (a *App) mutesPage(w http.ResponseWriter, r *http.Request) {
	u := current(r).User
	keywords, err := a.Store.mutedKeywords(r.Context(), u.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	feeds, err := a.Store.Feeds(r.Context(), u.ID, false)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if u.GroupOptin {
		household, err := a.Store.Feeds(r.Context(), u.ID, true)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		for _, f := range household {
			if !slices.ContainsFunc(feeds, func(own Feed) bool { return own.ID == f.ID }) {
				feeds = append(feeds, f)
			}
		}
	}
	all, err := a.Store.Groups(r.Context(), u)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	var groups []FeedGroup
	for _, g := range all {
		if !g.Household || u.GroupOptin {
			groups = append(groups, g)
		}
	}
	a.render(w, r, page{Title: "Muted words", Kind: "mutes", Notice: notice(r), Mutes: &mutesPage{Keywords: keywords, Feeds: feeds, Groups: groups, Full: len(keywords) >= maxMutedKeywords}}, http.StatusOK)
}

func formIDs(values []string) ([]int64, error) {
	if len(values) > maxMutedScopes {
		return nil, errMutedScope
	}
	var ids []int64
	for _, raw := range values {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 {
			return nil, errMutedScope
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (a *App) addMute(w http.ResponseWriter, r *http.Request) {
	form := r.PostForm
	for _, field := range []string{"phrase", "summary", "scope"} {
		if len(form[field]) > 1 {
			a.bad(w, r, "invalid muted word")
			return
		}
	}
	summary := form.Get("summary")
	scopeChoice := form.Get("scope")
	if (summary != "" && summary != "true") || (scopeChoice != "" && scopeChoice != "everywhere" && scopeChoice != "chosen") {
		a.bad(w, r, "invalid muted word")
		return
	}
	feeds, err := formIDs(form["feed"])
	if err == nil {
		var groups []int64
		groups, err = formIDs(form["group"])
		if err == nil {
			err = a.Store.addMutedKeyword(r.Context(), current(r).User.ID, form.Get("phrase"), summary == "true", scopeChoice != "chosen", feeds, groups)
		}
	}
	switch {
	case errors.Is(err, errMutedKeyword), errors.Is(err, errMutedKeywordLimit), errors.Is(err, errMutedKeywordTwice), errors.Is(err, errMutedScope):
		a.bad(w, r, err.Error())
	case err != nil:
		a.fail(w, r, err)
	default:
		http.Redirect(w, r, "/mutes?notice=muted", http.StatusSeeOther)
	}
}

func (a *App) removeMute(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	switch err := a.Store.removeMutedKeyword(r.Context(), current(r).User.ID, id); {
	case errors.Is(err, sql.ErrNoRows):
		a.problem(w, r, http.StatusNotFound, "", nil)
	case err != nil:
		a.fail(w, r, err)
	default:
		http.Redirect(w, r, "/mutes?notice=unmuted", http.StatusSeeOther)
	}
}
