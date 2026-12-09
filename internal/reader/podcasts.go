// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// maxEpisodeSeconds bounds durations and positions at 100 hours.
	maxEpisodeSeconds = 100 * 60 * 60
	// listeningPerPage keeps the Listening shelf finite.
	listeningPerPage = 30
	// maxListening bounds how many episodes one member can have in progress.
	maxListening = 1000
	// finishedSlack treats the last seconds of an episode as finished.
	finishedSlack = 5
)

// listeningSpeeds are the playback speeds a member can choose, in percent.
var listeningSpeeds = []int{50, 75, 100, 125, 150, 175, 200}

var (
	errListeningPosition = errors.New("send a listening position in seconds")
	errListeningSpeed    = errors.New("choose one of the listed playback speeds")
	errNoEpisode         = errors.New("this story has no episode to play")
	audioType            = regexp.MustCompile(`^audio/[a-z0-9][a-z0-9.+-]{0,60}$`)
	audioExtensions      = map[string]string{".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".ogg": "audio/ogg", ".oga": "audio/ogg", ".opus": "audio/ogg", ".wav": "audio/wav", ".flac": "audio/flac"}
)

// episode is the audio a feed attached to a story.
type episode struct {
	URL      string
	Type     string
	Duration int64
}

// episodeURL validates an enclosure address. The member's browser fetches it
// directly from the publisher, so only plain web addresses on public hosts
// are accepted: no other schemes, credentials, unusual ports, or addresses
// that would point a member's browser at their own network.
func episodeURL(raw, base string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, "\x00\r\n\t\\") {
		return "", false
	}
	ref, err := url.Parse(raw)
	if err != nil || ref.Scheme == "" && ref.Host == "" && ref.Path == "" {
		return "", false
	}
	if b, err := url.Parse(base); err == nil {
		ref = b.ResolveReference(ref)
	}
	clean, err := WebURL(ref.String())
	if err != nil {
		return "", false
	}
	u, err := url.Parse(clean)
	if err != nil {
		return "", false
	}
	host := strings.TrimSuffix(u.Hostname(), ".")
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") || !strings.Contains(host, ".") && net.ParseIP(host) == nil {
		return "", false
	}
	if ip, err := netip.ParseAddr(host); err == nil && !publicIP(ip) {
		return "", false
	}
	if _, ok := mediaHost(u.Host); !ok {
		return "", false
	}
	return clean, true
}

// episodeDuration reads itunes:duration and media:content durations: whole
// seconds, MM:SS or HH:MM:SS, with optional fractions. Anything else is
// unknown and returns 0.
func episodeDuration(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 32 {
		return 0
	}
	parts := strings.Split(raw, ":")
	if len(parts) > 3 {
		return 0
	}
	var total float64
	for i, part := range parts {
		if part == "" || strings.ContainsAny(part, "+-eE") {
			return 0
		}
		value, err := strconv.ParseFloat(part, 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
			return 0
		}
		if i < len(parts)-1 && (value != math.Trunc(value) || strings.Contains(part, ".")) {
			return 0
		}
		if i > 0 && value >= 60 {
			return 0
		}
		total = total*60 + value
	}
	if total < 1 || total > maxEpisodeSeconds {
		return 0
	}
	return int64(total)
}

func cleanAudioType(raw, address string) string {
	t := strings.ToLower(strings.TrimSpace(strings.SplitN(raw, ";", 2)[0]))
	if audioType.MatchString(t) {
		return t
	}
	if u, err := url.Parse(address); err == nil {
		return audioExtensions[strings.ToLower(path.Ext(u.Path))]
	}
	return ""
}

// entryEpisode finds the first audio enclosure in a feed item.
func entryEpisode(x xmlEntry, base string) episode {
	type candidate struct{ url, kind, medium, duration string }
	var candidates []candidate
	for _, e := range x.Enclosures {
		candidates = append(candidates, candidate{e.URL, e.Type, e.Medium, e.Duration})
	}
	for _, l := range x.Links {
		if l.Rel == "enclosure" {
			candidates = append(candidates, candidate{l.Href, l.Type, "", ""})
		}
	}
	for _, c := range append(x.Contents, x.MediaGroup.Contents...) {
		if c.URL != "" {
			candidates = append(candidates, candidate{c.URL, c.Type, c.Medium, c.Duration})
		}
	}
	for _, c := range candidates[:min(len(candidates), 32)] {
		kind := strings.ToLower(strings.TrimSpace(c.kind))
		if kind != "" && !strings.HasPrefix(kind, "audio/") || c.medium != "" && c.medium != "audio" {
			continue
		}
		address, ok := episodeURL(c.url, base)
		if !ok {
			continue
		}
		clean := cleanAudioType(kind, address)
		if clean == "" {
			continue
		}
		duration := episodeDuration(x.Duration)
		if duration == 0 {
			duration = episodeDuration(c.duration)
		}
		return episode{URL: address, Type: clean, Duration: duration}
	}
	return episode{}
}

// clock formats seconds as M:SS or H:MM:SS.
func clock(seconds int64) string {
	if seconds < 0 {
		seconds = 0
	}
	h, m, s := seconds/3600, seconds/60%60, seconds%60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}

// speedLabel shows a speed in percent as a multiplier such as 1.25x.
func speedLabel(percent int) string {
	return strconv.FormatFloat(float64(percent)/100, 'f', -1, 64) + "x"
}

func parseSpeed(raw string) (int, error) {
	value, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(raw), "x"), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, errListeningSpeed
	}
	percent := int(math.Round(value * 100))
	for _, allowed := range listeningSpeeds {
		if percent == allowed && math.Abs(value*100-float64(percent)) < 0.001 {
			return percent, nil
		}
	}
	return 0, errListeningSpeed
}

// parseSeconds reads a playback time sent by the browser.
func parseSeconds(raw string) (int64, error) {
	value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0, errListeningPosition
	}
	return int64(math.Min(value, maxEpisodeSeconds)), nil
}

// clampPosition keeps a position inside the episode. A known duration wins
// over the one the browser reports.
func clampPosition(position, known, reported int64) (int64, int64) {
	duration := known
	if duration == 0 {
		duration = min(max(reported, 0), maxEpisodeSeconds)
	}
	position = max(position, 0)
	if duration > 0 {
		position = min(position, duration)
	}
	return min(position, maxEpisodeSeconds), duration
}

func (s *Store) listeningSpeed(ctx context.Context, uid int64) (int, error) {
	speed := 100
	err := s.DB.QueryRowContext(ctx, `SELECT speed FROM listening_preferences WHERE user_id=?`, uid).Scan(&speed)
	if errors.Is(err, sql.ErrNoRows) {
		return 100, nil
	}
	return speed, err
}

func (s *Store) setListeningSpeed(ctx context.Context, uid int64, speed int) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO listening_preferences(user_id,speed) VALUES(?,?) ON CONFLICT(user_id) DO UPDATE SET speed=excluded.speed`, uid, speed)
	return err
}

func (s *Store) listeningPosition(ctx context.Context, uid, entry int64) (int64, error) {
	var position int64
	err := s.DB.QueryRowContext(ctx, `SELECT position FROM listening_positions WHERE user_id=? AND entry_id=?`, uid, entry).Scan(&position)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return position, err
}

// saveListening records where a member is in an episode they can read. The
// last seconds count as finished and clear the position, so the Listening
// shelf only holds episodes in progress.
func (s *Store) saveListening(ctx context.Context, uid, entry, position, reported int64, now time.Time) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var known int64
	var address string
	err = tx.QueryRowContext(ctx, `SELECT e.audio_url,e.audio_duration FROM entries e JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=? WHERE e.id=? AND `+readableStory, uid, entry, uid, uid, uid).Scan(&address, &known)
	if err != nil {
		return err
	}
	if address == "" {
		return errNoEpisode
	}
	position, duration := clampPosition(position, known, reported)
	if position < 1 || duration > 0 && position >= duration-finishedSlack {
		_, err = tx.ExecContext(ctx, `DELETE FROM listening_positions WHERE user_id=? AND entry_id=?`, uid, entry)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO listening_positions(user_id,entry_id,position,duration,updated) VALUES(?,?,?,?,?)
 ON CONFLICT(user_id,entry_id) DO UPDATE SET position=excluded.position,duration=excluded.duration,updated=excluded.updated`, uid, entry, position, duration, now.Unix())
		if err == nil {
			// Drop the oldest positions beyond the limit instead of refusing.
			_, err = tx.ExecContext(ctx, `DELETE FROM listening_positions WHERE user_id=? AND entry_id IN (SELECT entry_id FROM listening_positions WHERE user_id=? ORDER BY updated DESC,entry_id DESC LIMIT -1 OFFSET ?)`, uid, uid, maxListening)
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// listeningEpisode is one episode on the Listening shelf.
type listeningEpisode struct {
	EntryID            int64
	Title, Source      string
	Position, Duration int64
	Updated            int64
}

func (s *Store) listeningShelf(ctx context.Context, uid int64, page int) ([]listeningEpisode, bool, error) {
	if page < 0 || page > 10000 {
		return nil, false, errors.New("invalid page")
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT e.id,e.title,f.title,lp.position,lp.duration,lp.updated FROM listening_positions lp
 JOIN entries e ON e.id=lp.entry_id JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?
 WHERE lp.user_id=? AND e.audio_url<>'' AND `+readableStory+` ORDER BY lp.updated DESC,e.id DESC LIMIT ? OFFSET ?`,
		uid, uid, uid, uid, uid, listeningPerPage+1, page*listeningPerPage)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	var out []listeningEpisode
	for rows.Next() {
		var e listeningEpisode
		if err := rows.Scan(&e.EntryID, &e.Title, &e.Source, &e.Position, &e.Duration, &e.Updated); err != nil {
			return nil, false, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(out) > listeningPerPage
	if more {
		out = out[:listeningPerPage]
	}
	return out, more, nil
}

// listeningExport is one episode position in a personal export.
type listeningExport struct {
	FeedID   int64  `json:"feed_id"`
	Key      string `json:"key"`
	Position int64  `json:"position"`
	Duration int64  `json:"duration,omitempty"`
	Updated  int64  `json:"updated"`
}

func exportListening(ctx context.Context, tx *sql.Tx, uid int64) ([]listeningExport, int, error) {
	speed := 0
	if err := tx.QueryRowContext(ctx, `SELECT speed FROM listening_preferences WHERE user_id=?`, uid).Scan(&speed); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT e.feed_id,coalesce(nullif(e.original_key,''),e.key),lp.position,lp.duration,lp.updated
 FROM listening_positions lp JOIN entries e ON e.id=lp.entry_id WHERE lp.user_id=? ORDER BY lp.updated DESC,lp.entry_id LIMIT ?`, uid, maxListening)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []listeningExport
	for rows.Next() {
		var l listeningExport
		if err := rows.Scan(&l.FeedID, &l.Key, &l.Position, &l.Duration, &l.Updated); err != nil {
			return nil, 0, err
		}
		out = append(out, l)
	}
	return out, speed, rows.Err()
}

func validateListeningExport(items []listeningExport, speed int, sources map[int64]string) error {
	if len(items) > maxListening {
		return errors.New("reading-data file has too many listening positions")
	}
	if speed != 0 {
		if _, err := parseSpeed(speedLabel(speed)); err != nil {
			return errors.New("invalid playback speed")
		}
	}
	for _, l := range items {
		if sources[l.FeedID] == "" || l.Key == "" || len(l.Key) > 4096 || l.Position < 0 || l.Position > maxEpisodeSeconds ||
			l.Duration < 0 || l.Duration > maxEpisodeSeconds || l.Duration > 0 && l.Position > l.Duration {
			return errors.New("invalid listening position")
		}
	}
	return nil
}

// restoreListening attaches imported positions to episodes merged in the
// same transaction. A position already kept here wins.
func restoreListening(ctx context.Context, tx *sql.Tx, uid int64, items []listeningExport, speed int, feeds map[int64]int64) error {
	if speed != 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO listening_preferences(user_id,speed) VALUES(?,?) ON CONFLICT(user_id) DO NOTHING`, uid, speed); err != nil {
			return err
		}
	}
	for _, l := range items {
		if l.Position < 1 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO listening_positions(user_id,entry_id,position,duration,updated)
 SELECT ?,id,?,?,? FROM entries WHERE feed_id=? AND ((key=? AND import_owner IS NULL) OR (original_key=? AND import_owner=?))
 ORDER BY import_owner IS NOT NULL LIMIT 1 ON CONFLICT(user_id,entry_id) DO NOTHING`,
			uid, l.Position, l.Duration, l.Updated, feeds[l.FeedID], l.Key, l.Key, uid); err != nil {
			return err
		}
	}
	var total int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM listening_positions WHERE user_id=?`, uid).Scan(&total); err != nil {
		return err
	}
	if total > maxListening {
		return errors.New("too many listening positions")
	}
	return nil
}

// storyPolicy is the Content-Security-Policy for a story page. Pages with an
// episode may load media from the publisher; every other page keeps the
// default policy with no media sources at all. The second result reports
// whether the episode may play inline: an address whose host is not a plain
// DNS name or IP literal never reaches the header, and its page gets no
// player, because a feed could otherwise end media-src early and add
// directives of its own.
func storyPolicy(address string) (string, bool) {
	policy := basePolicy
	if address == "" {
		return policy, false
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Opaque != "" || u.User != nil {
		return policy, false
	}
	host, ok := mediaHost(u.Host)
	if !ok {
		return policy, false
	}
	media := "https:"
	if u.Scheme == "http" {
		// Allow only this publisher's host over plain HTTP; redirects to
		// HTTPS hosts stay covered by https:.
		media = "http://" + host + " https:"
	}
	return policy + "; media-src " + media, true
}

// hostChar reports whether c is an ASCII letter or digit.
func hostChar(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}

// mediaHost validates a URL host for use as a CSP host-source: a DNS name of
// letters, digits and inner hyphens, an IPv4 literal, or a bracketed IPv6
// literal without a zone, each with an optional decimal port. It returns the
// host in lower case. Anything else, including characters CSP treats as
// separators, wildcards or quotes, is refused.
func mediaHost(raw string) (string, bool) {
	if raw == "" || len(raw) > 262 {
		return "", false
	}
	name, port := raw, ""
	if strings.HasPrefix(raw, "[") {
		end := strings.IndexByte(raw, ']')
		if end < 0 {
			return "", false
		}
		name, port = raw[:end+1], raw[end+1:]
		ip, err := netip.ParseAddr(name[1 : len(name)-1])
		if err != nil || !ip.Is6() || ip.Zone() != "" {
			return "", false
		}
	} else {
		if i := strings.LastIndexByte(raw, ':'); i >= 0 {
			name, port = raw[:i], raw[i:]
		}
		if !dnsName(name) {
			return "", false
		}
	}
	if port != "" {
		digits := strings.TrimPrefix(port, ":")
		if digits == port || digits == "" || len(digits) > 5 || strings.Trim(digits, "0123456789") != "" {
			return "", false
		}
		if n, err := strconv.Atoi(digits); err != nil || n < 1 || n > 65535 {
			return "", false
		}
	}
	return strings.ToLower(name + port), true
}

// dnsName reports whether s is a DNS name or IPv4 literal made only of
// letters, digits, dots and hyphens, with labels of 1 to 63 characters that
// neither start nor end with a hyphen. A single trailing dot is refused
// because CSP host-sources do not allow it.
func dnsName(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if c != '-' && !hostChar(c) {
				return false
			}
		}
	}
	return true
}

// saveListeningPosition stores a position sent while an episode plays.
func (a *App) saveListeningPosition(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	if len(r.PostForm["position"]) != 1 || len(r.PostForm["duration"]) > 1 {
		a.bad(w, r, errListeningPosition.Error())
		return
	}
	position, err := parseSeconds(r.PostFormValue("position"))
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	var reported int64
	if raw := r.PostFormValue("duration"); raw != "" {
		if reported, err = parseSeconds(raw); err != nil {
			a.bad(w, r, err.Error())
			return
		}
	}
	err = a.Store.saveListening(r.Context(), current(r).User.ID, id, position, reported, time.Now())
	switch {
	case errors.Is(err, sql.ErrNoRows):
		a.problem(w, r, http.StatusNotFound, "", nil)
	case errors.Is(err, errNoEpisode):
		a.bad(w, r, err.Error())
	case err != nil:
		a.fail(w, r, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// saveListeningSpeed stores the member's playback speed. Without JavaScript
// the form returns to the page it came from.
func (a *App) saveListeningSpeed(w http.ResponseWriter, r *http.Request) {
	if len(r.PostForm["speed"]) != 1 {
		a.bad(w, r, errListeningSpeed.Error())
		return
	}
	speed, err := parseSpeed(r.PostFormValue("speed"))
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	if err := a.Store.setListeningSpeed(r.Context(), current(r).User.ID, speed); err != nil {
		a.fail(w, r, err)
		return
	}
	if r.Header.Get("Sec-Fetch-Mode") == "cors" || r.Header.Get("Sec-Fetch-Mode") == "same-origin" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, back(r), http.StatusSeeOther)
}

func (a *App) listeningPage(w http.ResponseWriter, r *http.Request) {
	pageNumber, err := sharePage(r)
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	p := page{Kind: "listening", Title: "Listening"}
	p.Listening, p.More, err = a.Store.listeningShelf(r.Context(), current(r).User.ID, pageNumber)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	p.Filter.Page = pageNumber
	p.Previous, p.Next = pageLink("/listening", pageNumber-1), pageLink("/listening", pageNumber+1)
	a.render(w, r, p, http.StatusOK)
}
