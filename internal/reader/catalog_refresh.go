// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hash/fnv"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/airencracken/tidings/internal/topics"
)

// Each server keeps the directory's profiles up to date itself, so Discover
// does not depend on the snapshot that shipped with the release. It checks
// one directory feed at a time, each about once a week, only in the
// categories the owner enabled. A source someone here already follows is
// profiled from the stories Tidings already fetched, with no extra request.
// The owner can turn the checks off under Admin; the shipped snapshot and
// any profiles already made stay in use.

const (
	// profileEvery is how often each directory source is checked.
	profileEvery = 7 * 24 * time.Hour
	// profileKept is how many of a source's newest stories its profile is
	// built from, gathered across checks.
	profileKept = 60
	// profileKeptFor is how long a story counts toward a profile.
	profileKeptFor = 120 * 24 * time.Hour
	// profileBody is how much of each story is kept.
	profileBody = 1000
)

// profileSet is the profiles Discover ranks with and how rare each word is
// across them.
type profileSet struct {
	profiles map[string]TopicProfile
	space    profileSpace
	places   *sourceMap
}

type profileCache struct {
	mu      sync.Mutex
	set     *profileSet
	running sync.Mutex
}

// CatalogRefreshEnabled is the owner's switch for keeping profiles current.
func (s *Store) CatalogRefreshEnabled(ctx context.Context) (bool, error) {
	var enabled bool
	err := s.DB.QueryRowContext(ctx, "SELECT catalog_refresh FROM instance_options WHERE id=1").Scan(&enabled)
	return enabled, err
}

// SetCatalogRefresh stores the owner's switch.
func (s *Store) SetCatalogRefresh(ctx context.Context, actor int64, enabled bool) error {
	result, err := s.DB.ExecContext(ctx, `UPDATE instance_options SET catalog_refresh=? WHERE id=1
 AND EXISTS(SELECT 1 FROM users WHERE id=? AND owner=1 AND suspended=0 AND join_nonce IS NULL)`, enabled, actor)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// storedProfiles are the profiles this server has made, by address.
func (s *Store) storedProfiles(ctx context.Context) (map[string]TopicProfile, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT url,profile FROM catalog_profiles WHERE profile<>''")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	profiles := map[string]TopicProfile{}
	for rows.Next() {
		var url, data string
		if err := rows.Scan(&url, &data); err != nil {
			return nil, err
		}
		var p TopicProfile
		if err := json.Unmarshal([]byte(data), &p); err != nil {
			continue
		}
		for i := range p.Terms {
			p.Terms[i].Stem = wordStem(p.Terms[i].Word)
		}
		profiles[url] = p
	}
	return profiles, rows.Err()
}

// profiles are the shipped snapshot with this server's own profiles over it.
func (a *App) profiles(ctx context.Context) (*profileSet, error) {
	a.profileCache.mu.Lock()
	defer a.profileCache.mu.Unlock()
	if a.profileCache.set != nil {
		return a.profileCache.set, nil
	}
	merged := maps.Clone(catalogProfiles())
	stored, err := a.Store.storedProfiles(ctx)
	if err != nil {
		return nil, err
	}
	for url, p := range stored {
		// One made before this version, or by an older net, has no place yet.
		if _, ok := topics.ParseSense(p.Sense); !ok {
			p.Sense = merged[url].Sense
		}
		merged[url] = p
	}
	set := &profileSet{profiles: merged, space: newProfileSpace(merged)}
	set.places = newSourceMap(merged, set.space)
	a.profileCache.set = set
	return set, nil
}

func (a *App) forgetProfiles() {
	a.profileCache.mu.Lock()
	a.profileCache.set = nil
	a.profileCache.mu.Unlock()
}

// profileDue spreads each source's weekly check over the week by its
// address, so checks do not bunch up after a quiet spell.
func profileDue(url string, checked int64, now time.Time) bool {
	if checked == 0 {
		return true
	}
	h := fnv.New32a()
	h.Write([]byte(url))
	spread := time.Duration(h.Sum32()%uint32(24*60)) * time.Minute
	return now.Sub(time.Unix(checked, 0)) >= profileEvery-12*time.Hour+spread
}

// profilesPerCheck is how many sources one minute's check takes on, so
// the whole directory is checked within about a week.
func profilesPerCheck(sources int) int {
	return max(1, int(math.Ceil(float64(sources)/(7*24*60))))
}

// StartProfileRefresh checks the next due directory sources in the
// background, unless a check is already running.
func (a *App) StartProfileRefresh(now time.Time) {
	if a.ctx.Err() != nil || !a.profileCache.running.TryLock() {
		return
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		defer a.profileCache.running.Unlock()
		if _, err := a.refreshProfiles(a.ctx, now); err != nil && a.ctx.Err() == nil {
			slog.Warn("directory profile check failed", "error", err)
		}
	}()
}

// refreshProfiles checks the directory sources due at now and returns how
// many it profiled.
func (a *App) refreshProfiles(ctx context.Context, now time.Time) (int, error) {
	on, err := a.Store.CatalogRefreshEnabled(ctx)
	if err != nil || !on {
		return 0, err
	}
	enabled, err := a.Store.CatalogCategories(ctx)
	if err != nil {
		return 0, err
	}
	checked := map[string]int64{}
	rows, err := a.Store.DB.QueryContext(ctx, "SELECT url,checked FROM catalog_profiles")
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var url string
		var at int64
		if err := rows.Scan(&url, &at); err != nil {
			rows.Close()
			return 0, err
		}
		checked[url] = at
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var due, listed []string
	for _, item := range a.Catalog {
		if !enabled[item.Category] || slices.Contains(listed, item.URL) {
			continue
		}
		listed = append(listed, item.URL)
		if profileDue(item.URL, checked[item.URL], now) {
			due = append(due, item.URL)
		}
	}
	slices.SortStableFunc(due, func(x, y string) int { return cmp.Compare(checked[x], checked[y]) })
	done := 0
	for _, url := range due[:min(profilesPerCheck(len(listed)), len(due))] {
		if ctx.Err() != nil {
			return done, ctx.Err()
		}
		ok, err := a.profileSource(ctx, url, now)
		if err != nil {
			return done, err
		}
		if ok {
			done++
		}
	}
	if done > 0 {
		a.forgetProfiles()
	}
	return done, nil
}

// profileSource brings one directory source's profile up to date and says
// whether its profile changed.
func (a *App) profileSource(ctx context.Context, url string, now time.Time) (bool, error) {
	if _, err := a.Store.DB.ExecContext(ctx, "INSERT INTO catalog_profiles(url) VALUES(?) ON CONFLICT(url) DO NOTHING", url); err != nil {
		return false, err
	}
	// Someone here follows it: its stories are already on this server.
	followed, err := a.Store.followedStories(ctx, url)
	if err != nil {
		return false, err
	}
	if len(followed) > 0 {
		return true, a.Store.saveProfileStories(ctx, url, followed, "", "", now)
	}
	var etag, modified string
	if err := a.Store.DB.QueryRowContext(ctx, "SELECT etag,modified FROM catalog_profiles WHERE url=?", url).Scan(&etag, &modified); err != nil {
		return false, err
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	result, err := a.Fetcher.Fetch(fetchCtx, url, etag, modified)
	cancel()
	switch {
	case err != nil && ctx.Err() != nil:
		return false, ctx.Err()
	case err != nil:
		_, err = a.Store.DB.ExecContext(ctx, "UPDATE catalog_profiles SET checked=?,failures=failures+1 WHERE url=?", now.Unix(), url)
		return false, err
	case result.Unchanged || result.Status == http.StatusNotModified:
		_, err = a.Store.DB.ExecContext(ctx, "UPDATE catalog_profiles SET checked=?,failures=0 WHERE url=?", now.Unix(), url)
		return false, err
	}
	return true, a.Store.saveProfileStories(ctx, url, result.Feed.Entries, result.ETag, result.Modified, now)
}

// followedStories are the newest stories of a directory source someone on
// this server follows, leaving out any member's private imports.
func (s *Store) followedStories(ctx context.Context, url string) ([]Entry, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT e.key,e.title,substr(e.body,1,?),e.published,e.url FROM entries e JOIN feeds f ON f.id=e.feed_id
 WHERE f.url=? AND e.import_owner IS NULL AND EXISTS(SELECT 1 FROM subscriptions s WHERE s.feed_id=f.id)
 ORDER BY e.published DESC,e.id DESC LIMIT ?`, profileBody*2, url, profileKept)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []Entry
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.Key, &e.Title, &e.Body, &e.Published, &e.URL); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// saveProfileStories adds a check's stories to the ones kept for a source,
// keeps the newest, and rebuilds its profile from them, in one transaction.
func (s *Store) saveProfileStories(ctx context.Context, url string, entries []Entry, etag, modified string, now time.Time) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, e := range entries {
		key := cmp.Or(e.Key, e.URL, e.Title)
		title := truncateRunes(plainText(e.Title, 500), 500)
		if key == "" || title == "" || e.Published > now.Add(24*time.Hour).Unix() {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO catalog_profile_stories(url,key,title,body,published,link) VALUES(?,?,?,?,?,?)
 ON CONFLICT(url,key) DO UPDATE SET title=excluded.title,body=excluded.body,published=excluded.published,link=excluded.link`,
			url, truncateRunes(key, 512), title, truncateRunes(plainText(e.Body, profileBody), profileBody), e.Published, storyLink(e.URL)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM catalog_profile_stories WHERE url=? AND (published<? OR rowid NOT IN
 (SELECT rowid FROM catalog_profile_stories WHERE url=? ORDER BY published DESC,key LIMIT ?))`,
		url, now.Add(-profileKeptFor).Unix(), url, profileKept); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "SELECT title,body,published FROM catalog_profile_stories WHERE url=? ORDER BY published DESC,key", url)
	if err != nil {
		return err
	}
	var kept []Entry
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.Title, &e.Body, &e.Published); err != nil {
			rows.Close()
			return err
		}
		kept = append(kept, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	profile := ""
	if len(kept) > 0 {
		data, err := json.Marshal(ProfileStories(kept, now))
		if err != nil {
			return err
		}
		profile = string(data)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE catalog_profiles SET checked=?,failures=0,etag=?,modified=?,profile=CASE WHEN ?='' THEN profile ELSE ? END WHERE url=?`,
		now.Unix(), truncateRunes(etag, 1024), truncateRunes(modified, 128), profile, profile, url); err != nil {
		return err
	}
	return tx.Commit()
}

// storyLink is a story's address if a member can open it.
func storyLink(raw string) string {
	address, err := WebURL(raw)
	if err != nil {
		return ""
	}
	return address
}

func truncateRunes(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit])
}

// profileStatus is what the owner sees about the checks.
type profileStatus struct {
	Enabled          bool
	Profiled, Listed int
}

func (a *App) profileStatus(ctx context.Context) (profileStatus, error) {
	var st profileStatus
	var err error
	if st.Enabled, err = a.Store.CatalogRefreshEnabled(ctx); err != nil {
		return st, err
	}
	enabled, err := a.Store.CatalogCategories(ctx)
	if err != nil {
		return st, err
	}
	stored, err := a.Store.storedProfiles(ctx)
	if err != nil {
		return st, err
	}
	for _, item := range a.Catalog {
		if enabled[item.Category] {
			st.Listed++
			if _, ok := stored[item.URL]; ok {
				st.Profiled++
			}
		}
	}
	return st, nil
}

// saveCatalogRefresh serves POST /admin/discovery, the owner's switch.
func (a *App) saveCatalogRefresh(w http.ResponseWriter, r *http.Request) {
	if !current(r).User.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	values := r.PostForm["enabled"]
	if len(values) > 1 || len(values) == 1 && values[0] != "true" {
		a.bad(w, r, "Choose whether Tidings keeps directory profiles up to date")
		return
	}
	err := a.Store.SetCatalogRefresh(r.Context(), current(r).User.ID, len(values) == 1)
	if errors.Is(err, sql.ErrNoRows) {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/admin?notice=discovery-profiles#discovery-profiles", http.StatusSeeOther)
}
