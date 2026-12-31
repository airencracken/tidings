// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Tidings learns abbreviations from stories that spell them out, such as
// "electric vehicle (EV)". A member's come only from sources they follow, and
// two of those have to agree.
const (
	// spelledText is how much of a story is searched, in bytes.
	spelledText = 4000
	// spelledMost is how many one story can add, and sourceAbbreviations how
	// many are kept for each source, newest first.
	spelledMost         = 8
	sourceAbbreviations = 200
	abbreviationSources = 2
	abbreviationBatch   = 1000
	// exactCase marks a muted form that has to be in capitals. Words from
	// interestWords never have it.
	exactCase = "="
)

type abbreviation struct {
	Short string
	// Words tells full names apart, without plurals. Phrase is how a story
	// wrote it.
	Words, Phrase string
}

var (
	shortAfterName  = regexp.MustCompile(`\(([A-Z][A-Za-z0-9]{0,5}[A-Z0-9])s?\)`)
	shortBeforeName = regexp.MustCompile(`\b([A-Z][A-Za-z0-9]{0,5}[A-Z0-9])s? \(([^()]{5,80})\)`)
	spelledWord     = regexp.MustCompile(`[\p{L}\p{N}]+(?:['’\-][\p{L}\p{N}]+)*`)
)

// joiningWord says a word of a name often has no letter in its abbreviation.
func joiningWord(word string) bool {
	switch word {
	case "a", "an", "and", "for", "in", "of", "on", "the", "to":
		return true
	}
	return false
}

// spellsOut says whether the first letters of the words make the short form.
func spellsOut(words []string, short string) bool {
	var all, main strings.Builder
	parts := 0
	for _, word := range words {
		for part := range strings.SplitSeq(strings.ToLower(word), "-") {
			if part == "" {
				continue
			}
			parts++
			first := []rune(part)[0]
			all.WriteRune(first)
			if !joiningWord(part) {
				main.WriteRune(first)
			}
		}
	}
	short = strings.ToLower(short)
	return parts > 1 && !joiningWord(strings.ToLower(words[0])) && (all.String() == short || main.String() == short)
}

// nameKey is a full name without the differences that don't matter: capitals,
// hyphens, plurals and possessives.
func nameKey(name string) string {
	name = strings.ToLower(name)
	name = strings.NewReplacer("'s", "", "’s", "", "s' ", "s ", "s’ ", "s ").Replace(name + " ")
	words := strings.Fields(interestWords(name))
	for i, word := range words {
		words[i] = topicWord(word)
	}
	return strings.Join(words, " ")
}

// spelledOut finds the abbreviations a text spells out.
func spelledOut(text string) []abbreviation {
	if len(text) > spelledText {
		text = strings.ToValidUTF8(text[:spelledText], "")
	}
	var out []abbreviation
	add := func(short string, words []string) {
		phrase := strings.Join(words, " ")
		a := abbreviation{Short: short, Words: nameKey(phrase), Phrase: phrase}
		if len(phrase) > 100 || len(a.Words) < 3 || len(a.Words) > 100 || len(out) == spelledMost || slices.ContainsFunc(out, func(o abbreviation) bool { return o.Short == a.Short && o.Words == a.Words }) {
			return
		}
		out = append(out, a)
	}
	for _, at := range shortAfterName.FindAllStringSubmatchIndex(text, 4*spelledMost) {
		short := text[at[2]:at[3]]
		before := text[max(0, at[0]-120):at[0]]
		// A name doesn't run over the end of a sentence or into other brackets.
		if cut := strings.LastIndexAny(before, ".!?;:()\n"); cut >= 0 {
			before = before[cut+1:]
		}
		words := spelledWord.FindAllString(strings.ToValidUTF8(before, ""), -1)
		for n := 1; n <= min(len(words), len(short)+3); n++ {
			if run := words[len(words)-n:]; spellsOut(run, short) {
				add(short, run)
				break
			}
		}
	}
	for _, m := range shortBeforeName.FindAllStringSubmatch(text, 4*spelledMost) {
		words := spelledWord.FindAllString(m[2], -1)
		if len(words) > 1 && strings.EqualFold(words[0], "the") {
			words = words[1:]
		}
		if len(words) > 0 && spellsOut(words, m[1]) {
			add(m[1], words)
		}
	}
	return out
}

// inCapitals says whether a text has an abbreviation, written as one. The words
// around it have to be written normally, or "WHO WILL PAY FOR IT" would mention
// the World Health Organization.
func inCapitals(text, short string) bool {
	for from := 0; ; {
		i := strings.Index(text[from:], short)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(short)
		from = end
		rest := strings.TrimPrefix(text[end:], "s")
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		after, _ := utf8.DecodeRuneInString(rest)
		if start > 0 && !notWord(before) || rest != "" && !notWord(after) {
			continue
		}
		loud, calm := 0, 0
		count := func(words []string) {
			for _, word := range words {
				switch {
				case len(word) < 2 || !strings.ContainsFunc(word, unicode.IsLetter):
				case strings.ContainsFunc(word, unicode.IsLower):
					calm++
				default:
					loud++
				}
			}
		}
		left := strings.FieldsFunc(text[max(0, start-60):start], notWord)
		right := strings.FieldsFunc(rest[:min(60, len(rest))], notWord)
		count(left[max(0, len(left)-3):])
		count(right[:min(3, len(right))])
		if loud <= calm {
			return true
		}
	}
}

func notWord(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }

// otherForm is another way to write a topic. An abbreviation has no Words, since
// it has to be in capitals.
type otherForm struct{ Words, Shown string }

// otherForms are the abbreviation of a topic, or the full name when the topic is
// one.
func otherForms(known []abbreviation, topic string) []otherForm {
	key := nameKey(topic)
	var out []otherForm
	for _, a := range known {
		switch key {
		case a.Words:
			out = append(out, otherForm{Shown: a.Short})
		case topicWord(strings.ToLower(a.Short)):
			out = append(out, otherForm{interestWords(a.Phrase), a.Phrase})
		}
	}
	return out[:min(len(out), 8)]
}

// agreedAbbreviations keeps the abbreviations that enough sites spell out the
// same way. One with two such meanings says nothing, so it is left out.
func agreedAbbreviations(seen map[abbreviation]map[string]bool) []abbreviation {
	type name struct{ short, words string }
	sites, phrase := map[name]map[string]bool{}, map[name]abbreviation{}
	for a, from := range seen {
		n := name{a.Short, a.Words}
		if sites[n] == nil {
			sites[n] = map[string]bool{}
		}
		for site := range from {
			sites[n][site] = true
		}
		// The most common way to write it, and then the first by name.
		if best, ok := phrase[n]; !ok || cmp.Or(cmp.Compare(len(from), len(seen[best])), cmp.Compare(best.Phrase, a.Phrase)) > 0 {
			phrase[n] = a
		}
	}
	meanings := map[string]int{}
	for n, from := range sites {
		if len(from) >= abbreviationSources {
			meanings[n.short]++
		}
	}
	var out []abbreviation
	for n, from := range sites {
		if len(from) >= abbreviationSources && meanings[n.short] == 1 {
			out = append(out, phrase[n])
		}
	}
	slices.SortFunc(out, func(a, b abbreviation) int { return cmp.Compare(a.Short, b.Short) })
	return out
}

// readAbbreviations looks through stories it hasn't read yet. What members
// imported or saved themselves is left out.
func (a *App) readAbbreviations(ctx context.Context) error {
	for ctx.Err() == nil {
		rows, err := a.Store.DB.QueryContext(ctx, `SELECT id,feed_id,title,CASE WHEN instr(body,'(')>0 THEN substr(body,1,?) ELSE '' END
 FROM entries WHERE id>? AND import_owner IS NULL AND site='' ORDER BY id LIMIT ?`, spelledText, a.abbreviationsRead, abbreviationBatch)
		if err != nil {
			return err
		}
		type sighting struct {
			feed, story int64
			abbreviation
		}
		last, count := a.abbreviationsRead, 0
		var found []sighting
		for rows.Next() {
			var feed int64
			var title, body string
			if err := rows.Scan(&last, &feed, &title, &body); err != nil {
				_ = rows.Close()
				return err
			}
			count++
			for _, one := range spelledOut(title + ".\n" + body) {
				found = append(found, sighting{feed, last, one})
			}
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(found) > 0 {
			tx, err := a.Store.DB.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			for _, s := range found {
				if _, err = tx.ExecContext(ctx, `INSERT INTO abbreviations(feed_id,short,words,phrase,seen) SELECT id,?,?,?,? FROM feeds WHERE id=?
 ON CONFLICT(feed_id,short,words) DO UPDATE SET seen=max(seen,excluded.seen)`, s.Short, s.Words, s.Phrase, s.story, s.feed); err != nil {
					break
				}
			}
			if err == nil {
				_, err = tx.ExecContext(ctx, `DELETE FROM abbreviations WHERE (feed_id,short,words) IN (
 SELECT feed_id,short,words FROM (SELECT feed_id,short,words,row_number() OVER (PARTITION BY feed_id ORDER BY seen DESC,short,words) AS place FROM abbreviations) WHERE place>?)`, sourceAbbreviations)
			}
			if err == nil {
				err = tx.Commit()
			}
			if err != nil {
				_ = tx.Rollback()
				return err
			}
		}
		a.abbreviationsRead = last
		if count < abbreviationBatch {
			return nil
		}
	}
	return ctx.Err()
}

// learnAbbreviations works out what one member's sources agree on, and gives
// their muted topics the other forms.
func (s *Store) learnAbbreviations(ctx context.Context, uid int64) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT a.short,a.words,a.phrase,f.url FROM abbreviations a JOIN feeds f ON f.id=a.feed_id WHERE a.feed_id IN (`+followedFeeds+`)`, uid, uid)
	if err != nil {
		return err
	}
	seen := map[abbreviation]map[string]bool{}
	for rows.Next() {
		var one abbreviation
		var address string
		if err := rows.Scan(&one.Short, &one.Words, &one.Phrase, &address); err != nil {
			_ = rows.Close()
			return err
		}
		if seen[one] == nil {
			seen[one] = map[string]bool{}
		}
		seen[one][citedSite(address)] = true
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	agreed := agreedAbbreviations(seen)
	known, err := knownAbbreviations(ctx, s.DB, uid)
	if err != nil || slices.Equal(agreed, known) {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "DELETE FROM known_abbreviations WHERE user_id=?", uid); err != nil {
		return err
	}
	for _, one := range agreed {
		if _, err := tx.ExecContext(ctx, "INSERT INTO known_abbreviations(user_id,short,words,phrase) SELECT id,?,?,? FROM users WHERE id=?", one.Short, one.Words, one.Phrase, uid); err != nil {
			return err
		}
	}
	mutes, err := tx.QueryContext(ctx, "SELECT topic,also FROM muted_topics WHERE user_id=?", uid)
	if err != nil {
		return err
	}
	changed := map[string]string{}
	for mutes.Next() {
		var topic, also string
		if err := mutes.Scan(&topic, &also); err != nil {
			_ = mutes.Close()
			return err
		}
		if now := formsJSON(agreed, topic); now != also {
			changed[topic] = now
		}
	}
	_ = mutes.Close()
	if err := mutes.Err(); err != nil {
		return err
	}
	for topic, also := range changed {
		// What gives the topic away has to be learned again.
		if _, err := tx.ExecContext(ctx, "UPDATE muted_topics SET also=?,learned=0 WHERE user_id=? AND topic=?", also, uid, topic); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// formsJSON is what muted_topics keeps: normalized words, or an abbreviation
// marked with exactCase.
func formsJSON(known []abbreviation, topic string) string {
	forms := []string{}
	for _, form := range otherForms(known, topic) {
		if form.Words == "" {
			forms = append(forms, exactCase+form.Shown)
		} else {
			forms = append(forms, form.Words)
		}
	}
	encoded, _ := json.Marshal(forms)
	return string(encoded)
}

func knownAbbreviations(ctx context.Context, db queryer, uid int64) ([]abbreviation, error) {
	rows, err := db.QueryContext(ctx, "SELECT short,words,phrase FROM known_abbreviations WHERE user_id=? ORDER BY short", uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []abbreviation
	for rows.Next() {
		var one abbreviation
		if err := rows.Scan(&one.Short, &one.Words, &one.Phrase); err != nil {
			return nil, err
		}
		out = append(out, one)
	}
	return out, rows.Err()
}

// StartMuteWork learns abbreviations and what gives muted topics away, unless
// it is doing that already. Pages never wait for it.
func (a *App) StartMuteWork() {
	if a.ctx.Err() != nil || !a.muteWork.TryLock() {
		return
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		defer a.muteWork.Unlock()
		if err := a.learnMutes(a.ctx, time.Now()); err != nil && a.ctx.Err() == nil {
			slog.Warn("learn abbreviations and muted topics", "error", err)
		}
	}()
}
