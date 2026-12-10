// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/airencracken/comfylib/displaytime"
)

// The morning edition is an optional daily page per member: a few stories
// from each of their groups that were published since their last edition,
// ranked by the member's own signals, and then an end. Editions start each
// day at a local time the member picks, in their display time zone, and are
// built when the member opens the page. Nothing is sent anywhere.
const (
	editionPerGroup   = 3
	editionCandidates = 400
	editionMaxDays    = 7
	editionVisitDays  = 90
	editionSaveWeight = 3
	editionMaxGroups  = 100
	defaultEditionAt  = 6 * 60
)

// editionSettings are a member's morning edition choices.
type editionSettings struct {
	Enabled     bool
	StartMinute int
	EveryGroup  bool
	Groups      []int64
}

// StartClock is the start time as HH:MM for a time input.
func (e editionSettings) StartClock() string {
	return fmt.Sprintf("%02d:%02d", e.StartMinute/60, e.StartMinute%60)
}

// Chosen reports whether the member picked a group.
func (e editionSettings) Chosen(id int64) bool { return slices.Contains(e.Groups, id) }

func (s *Store) editionSettings(ctx context.Context, uid int64) (editionSettings, error) {
	set := editionSettings{StartMinute: defaultEditionAt, EveryGroup: true}
	err := s.DB.QueryRowContext(ctx, `SELECT enabled,start_minute,every_group FROM morning_editions WHERE user_id=?`, uid).Scan(&set.Enabled, &set.StartMinute, &set.EveryGroup)
	if errors.Is(err, sql.ErrNoRows) {
		return set, nil
	}
	if err != nil {
		return set, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT group_id FROM morning_edition_groups WHERE user_id=? ORDER BY group_id`, uid)
	if err != nil {
		return set, err
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return set, errors.Join(err, rows.Close())
		}
		set.Groups = append(set.Groups, id)
	}
	return set, errors.Join(rows.Err(), rows.Close())
}

var errEditionGroups = errors.New("choose at least one of your groups, or every group")

// saveEditionSettings stores a member's choices. Chosen groups must be ones
// the member can read: their own, or household groups when they follow the
// household table.
func (s *Store) saveEditionSettings(ctx context.Context, u User, set editionSettings) error {
	if set.StartMinute < 0 || set.StartMinute > 1439 || len(set.Groups) > editionMaxGroups {
		return errors.New("invalid morning edition settings")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if !set.EveryGroup {
		if len(set.Groups) == 0 {
			return errEditionGroups
		}
		for _, id := range set.Groups {
			var visible bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM feed_groups g JOIN users u ON u.id=? WHERE g.id=? AND (g.user_id=u.id OR (g.user_id IS NULL AND u.group_optin=1)))`, u.ID, id).Scan(&visible); err != nil {
				return err
			}
			if !visible {
				return errEditionGroups
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO morning_editions(user_id,enabled,start_minute,every_group) VALUES(?,?,?,?)
 ON CONFLICT(user_id) DO UPDATE SET enabled=excluded.enabled,start_minute=excluded.start_minute,every_group=excluded.every_group`, u.ID, set.Enabled, set.StartMinute, set.EveryGroup); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM morning_edition_groups WHERE user_id=?`, u.ID); err != nil {
		return err
	}
	if !set.EveryGroup {
		for _, id := range set.Groups {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO morning_edition_groups(user_id,group_id) VALUES(?,?)`, u.ID, id); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// editionStart is when the edition current at now began: the latest
// start-minute local time in loc at or before now. Across a daylight saving
// change a start time that does not exist that day moves forward with the
// clocks, as time.Date normalises it.
func editionStart(now time.Time, loc *time.Location, minute int) time.Time {
	local := now.In(loc)
	y, m, d := local.Date()
	start := time.Date(y, m, d, minute/60, minute%60, 0, 0, loc)
	if start.After(now) {
		start = time.Date(y, m, d-1, minute/60, minute%60, 0, 0, loc)
	}
	return start
}

// daysBefore is the same local start time n days before start.
func daysBefore(start time.Time, n int, minute int) time.Time {
	y, m, d := start.Date()
	return time.Date(y, m, d-n, minute/60, minute%60, 0, 0, start.Location())
}

// openEdition fixes the window of the member's current edition: from the
// start of the last edition they opened, at most editionMaxDays back, or the
// day before for a first edition, to the current edition's start. Reopening
// the same edition keeps its window, so its stories stay put.
func (s *Store) openEdition(ctx context.Context, uid int64, set editionSettings, now time.Time, loc *time.Location) (time.Time, time.Time, error) {
	current := editionStart(now, loc, set.StartMinute)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	defer func() { _ = tx.Rollback() }()
	var last, from int64
	if err := tx.QueryRowContext(ctx, `SELECT edition_start,window_from FROM morning_editions WHERE user_id=?`, uid).Scan(&last, &from); err != nil {
		return time.Time{}, time.Time{}, err
	}
	if last != current.Unix() {
		floor := daysBefore(current, editionMaxDays, set.StartMinute).Unix()
		from = last
		if from == 0 || from >= current.Unix() {
			from = daysBefore(current, 1, set.StartMinute).Unix()
		}
		from = max(from, floor)
		if _, err := tx.ExecContext(ctx, `UPDATE morning_editions SET edition_start=?,window_from=? WHERE user_id=?`, current.Unix(), from, uid); err != nil {
			return time.Time{}, time.Time{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return time.Time{}, time.Time{}, err
	}
	return time.Unix(from, 0).In(loc), current, nil
}

// editionStory is one story in an edition.
type editionStory struct {
	ID        int64
	FeedID    int64
	Title     string
	Source    string
	Published int64
	Read      bool
	Saved     bool
	score     int
}

// editionSection is one group's part of an edition.
type editionSection struct {
	GroupID int64
	Name    string
	Stories []editionStory
	// More counts the group's other stories in the window, up to the
	// candidate limit; Capped says there may be more than that.
	More   int
	Capped bool
}

// morningEdition is one member's edition.
type morningEdition struct {
	From, Until time.Time
	Sections    []editionSection
	Count       int
	IDs         []int64
}

// editionSignals scores each source by the member's own habits: saving a
// story from it counts editionSaveWeight, opening one in the last
// editionVisitDays counts one. Nothing about other members is used.
func (s *Store) editionSignals(ctx context.Context, uid int64, now time.Time) (map[int64]int, error) {
	scores := map[int64]int{}
	rows, err := s.DB.QueryContext(ctx, `SELECT e.feed_id,?*count(*) FROM states st JOIN entries e ON e.id=st.entry_id WHERE st.user_id=? AND st.saved=1 GROUP BY e.feed_id
UNION ALL SELECT e.feed_id,count(*) FROM story_visits v JOIN entries e ON e.id=v.entry_id WHERE v.user_id=? AND v.opened>=? GROUP BY e.feed_id`,
		editionSaveWeight, uid, uid, now.AddDate(0, 0, -editionVisitDays).Unix())
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var feed int64
		var score int
		if err := rows.Scan(&feed, &score); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		scores[feed] += score
	}
	return scores, errors.Join(rows.Err(), rows.Close())
}

// rankEdition orders candidates by score, then newest first, and picks up to
// n, taking at most one story per source until every source with a story
// has had a turn.
func rankEdition(candidates []editionStory, n int, taken map[int64]bool) ([]editionStory, int) {
	slices.SortStableFunc(candidates, func(a, b editionStory) int {
		if a.score != b.score {
			return b.score - a.score
		}
		if a.Published != b.Published {
			if a.Published > b.Published {
				return -1
			}
			return 1
		}
		if a.ID > b.ID {
			return -1
		}
		return 1
	})
	var picked []editionStory
	sources := map[int64]bool{}
	for pass := 0; pass < 2 && len(picked) < n; pass++ {
		for _, c := range candidates {
			if len(picked) == n {
				break
			}
			if taken[c.ID] || (pass == 0 && sources[c.FeedID]) {
				continue
			}
			taken[c.ID] = true
			sources[c.FeedID] = true
			picked = append(picked, c)
		}
	}
	// Keep the picked stories in rank order.
	slices.SortStableFunc(picked, func(a, b editionStory) int {
		return slices.IndexFunc(candidates, func(c editionStory) bool { return c.ID == a.ID }) - slices.IndexFunc(candidates, func(c editionStory) bool { return c.ID == b.ID })
	})
	more := 0
	for _, c := range candidates {
		if !taken[c.ID] {
			more++
		}
	}
	return picked, more
}

// editionGroups lists the groups an edition draws from, in the order the
// reading table shows them. With no groups at all, the edition has one
// section for all of the member's sources.
func (s *Store) editionGroups(ctx context.Context, u User, set editionSettings) ([]FeedGroup, error) {
	all, err := s.Groups(ctx, u)
	if err != nil {
		return nil, err
	}
	var groups []FeedGroup
	for _, g := range all {
		if g.Household && !u.GroupOptin {
			continue
		}
		if set.EveryGroup || set.Chosen(g.ID) {
			groups = append(groups, g)
		}
	}
	if len(all) == 0 {
		groups = []FeedGroup{{Name: "Your sources"}}
	}
	return groups, nil
}

// buildEdition gathers the stories of one edition window.
func (s *Store) buildEdition(ctx context.Context, u User, set editionSettings, from, until, now time.Time) (morningEdition, error) {
	edition := morningEdition{From: from, Until: until}
	groups, err := s.editionGroups(ctx, u, set)
	if err != nil {
		return edition, err
	}
	signals, err := s.editionSignals(ctx, u.ID, now)
	if err != nil {
		return edition, err
	}
	taken := map[int64]bool{}
	for _, g := range groups {
		where, args := entryWhere(u.ID, Filter{View: "all", GroupID: g.ID, Since: from.Unix(), Until: until.Unix()})
		rows, err := s.DB.QueryContext(ctx, `SELECT e.id,e.feed_id,e.title,f.title,e.published,coalesce(st.read,0),coalesce(st.saved,0)
 FROM entries e JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
 WHERE `+where+` ORDER BY e.published DESC,e.id DESC LIMIT ?`, append(append([]any{u.ID}, args...), editionCandidates)...)
		if err != nil {
			return edition, err
		}
		var candidates []editionStory
		for rows.Next() {
			var c editionStory
			if err := rows.Scan(&c.ID, &c.FeedID, &c.Title, &c.Source, &c.Published, &c.Read, &c.Saved); err != nil {
				return edition, errors.Join(err, rows.Close())
			}
			c.score = signals[c.FeedID]
			candidates = append(candidates, c)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return edition, err
		}
		picked, more := rankEdition(candidates, editionPerGroup, taken)
		if len(picked) == 0 {
			continue
		}
		edition.Sections = append(edition.Sections, editionSection{GroupID: g.ID, Name: g.Name, Stories: picked, More: more, Capped: len(candidates) == editionCandidates})
		edition.Count += len(picked)
		for _, story := range picked {
			edition.IDs = append(edition.IDs, story.ID)
		}
	}
	return edition, nil
}

// editionPage is what the edition template shows.
type editionPage struct {
	Settings editionSettings
	Edition  morningEdition
	Heading  string
	Covers   string
	Next     string
}

func (a *App) edition(w http.ResponseWriter, r *http.Request) {
	u := current(r).User
	set, err := a.Store.editionSettings(r.Context(), u.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	p := page{Title: "Morning edition", Kind: "edition", Notice: notice(r), EditionPage: &editionPage{Settings: set}}
	if !set.Enabled {
		a.render(w, r, p, http.StatusOK)
		return
	}
	loc := displaytime.New(u.Timezone).Location()
	now := time.Now()
	from, until, err := a.Store.openEdition(r.Context(), u.ID, set, now, loc)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	p.EditionPage.Edition, err = a.Store.buildEdition(r.Context(), u, set, from, until, now)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	p.EditionPage.Heading = until.Format("Monday, January 2")
	p.EditionPage.Covers = fmt.Sprintf("Stories published from %s to %s.", editionMoment(from, until), until.Format("15:04 Monday"))
	next := daysBefore(until, -1, set.StartMinute)
	p.EditionPage.Next = next.Format("15:04 Monday")
	p.ReturnTo = "/edition"
	a.render(w, r, p, http.StatusOK)
}

// editionMoment names the start of a window, with its date when it is more
// than a day before the end.
func editionMoment(from, until time.Time) string {
	if until.Sub(from) > 36*time.Hour {
		return from.Format("15:04 Monday, January 2")
	}
	return from.Format("15:04 Monday")
}

// parseEditionForm reads the morning edition settings form.
func parseEditionForm(form url.Values) (editionSettings, error) {
	set := editionSettings{}
	for _, field := range []string{"enabled", "start", "groups"} {
		if len(form[field]) > 1 {
			return set, errors.New("invalid morning edition settings")
		}
	}
	switch form.Get("enabled") {
	case "true":
		set.Enabled = true
	case "":
	default:
		return set, errors.New("invalid morning edition settings")
	}
	start := form.Get("start")
	if start == "" {
		start = "06:00"
	}
	clock, err := time.Parse("15:04", start)
	if err != nil || len(start) != 5 {
		return set, errors.New("choose a start time such as 06:30")
	}
	set.StartMinute = clock.Hour()*60 + clock.Minute()
	switch form.Get("groups") {
	case "every", "":
		set.EveryGroup = true
	case "chosen":
		if len(form["group"]) > editionMaxGroups {
			return set, errors.New("invalid morning edition settings")
		}
		for _, raw := range form["group"] {
			id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
			if err != nil || id < 1 {
				return set, errors.New("invalid group")
			}
			if !slices.Contains(set.Groups, id) {
				set.Groups = append(set.Groups, id)
			}
		}
	default:
		return set, errors.New("invalid morning edition settings")
	}
	return set, nil
}

func (a *App) saveEdition(w http.ResponseWriter, r *http.Request) {
	set, err := parseEditionForm(r.PostForm)
	if err == nil {
		err = a.Store.saveEditionSettings(r.Context(), current(r).User, set)
	}
	if err != nil {
		if errors.Is(err, errEditionGroups) || strings.HasPrefix(err.Error(), "choose") || strings.HasPrefix(err.Error(), "invalid") {
			a.bad(w, r, err.Error())
			return
		}
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/account?notice=edition#morning-edition", http.StatusSeeOther)
}
