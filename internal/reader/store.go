package reader

import (
	"cmp"
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/airencracken/comfylib/analytics"
	"github.com/airencracken/comfylib/autobackup"
	"github.com/airencracken/comfylib/displaytime"
	"github.com/airencracken/comfylib/twofactor"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

//go:embed schema.sql
var schema string

//go:embed migration_v2.sql
var migrationV2 string

//go:embed migration_v3.sql
var migrationV3 string

//go:embed migration_v4.sql
var migrationV4 string

//go:embed migration_v5.sql
var migrationV5 string

//go:embed migration_v6.sql
var migrationV6 string

//go:embed migration_v9.sql
var migrationV9 string

//go:embed migration_v10.sql
var migrationV10 string

//go:embed migration_v11.sql
var migrationV11 string

//go:embed migration_v12.sql
var migrationV12 string

//go:embed migration_v13.sql
var migrationV13 string

//go:embed migration_v14.sql
var migrationV14 string

//go:embed migration_v15.sql
var migrationV15 string

//go:embed migration_v16.sql
var migrationV16 string

//go:embed migration_v17.sql
var migrationV17 string

//go:embed migration_v18.sql
var migrationV18 string

//go:embed migration_v19.sql
var migrationV19 string

//go:embed migration_v20.sql
var migrationV20 string

//go:embed migration_v21.sql
var migrationV21 string

//go:embed migration_v23.sql
var migrationV23 string

//go:embed migration_v24.sql
var migrationV24 string

//go:embed migration_v25.sql
var migrationV25 string

//go:embed migration_v26.sql
var migrationV26 string

//go:embed migration_v28.sql
var migrationV28 string

//go:embed migration_v29.sql
var migrationV29 string

//go:embed migration_v30.sql
var migrationV30 string

//go:embed migration_v32.sql
var migrationV32 string

//go:embed migration_v33.sql
var migrationV33 string

//go:embed migration_v34.sql
var migrationV34 string

//go:embed migration_v35.sql
var migrationV35 string

//go:embed migration_v36.sql
var migrationV36 string

//go:embed migration_v37.sql
var migrationV37 string

//go:embed migration_v38.sql
var migrationV38 string

//go:embed migration_v39.sql
var migrationV39 string

//go:embed migration_v40.sql
var migrationV40 string

//go:embed migration_v41.sql
var migrationV41 string

const currentSchema = 41

type addedColumn struct{ name, definition string }

// inviteLinkColumns tie an invitation to the share link that offers it
// (schema 41). An ordinary invitation has none.
var inviteLinkColumns = []addedColumn{
	{"share_link_id", "INTEGER REFERENCES share_links(id) ON DELETE CASCADE"},
}

// linkPlacesColumns hold the owner's switch for share links that let people
// join straight away (schema 41). It is off until an owner turns it on.
var linkPlacesColumns = []addedColumn{
	{"link_places", "INTEGER NOT NULL DEFAULT 0 CHECK(link_places IN(0,1))"},
}

// episodeColumns are the entries columns schema 21 adds for podcast episodes.
var episodeColumns = []addedColumn{
	{"audio_url", "TEXT NOT NULL DEFAULT '' CHECK(length(audio_url)<=2048)"},
	{"audio_type", "TEXT NOT NULL DEFAULT '' CHECK(length(audio_type)<=70)"},
	{"audio_duration", "INTEGER NOT NULL DEFAULT 0 CHECK(audio_duration BETWEEN 0 AND 360000)"},
}

// readingTokenColumns are the reading_tokens columns schema 22 adds. Every
// token issued before scopes existed could read the reading shelf and nothing
// else, so existing rows hold the read scope.
var readingTokenColumns = []addedColumn{
	{"scopes", "TEXT NOT NULL DEFAULT 'read' CHECK(length(scopes) BETWEEN 1 AND 512)"},
}

// readingTokenTermsColumns are the reading_tokens columns schema 31 adds.
// Tokens already issued keep the first wording their owners approved.
var readingTokenTermsColumns = []addedColumn{
	{"terms", "INTEGER NOT NULL DEFAULT 1 CHECK(terms>=1)"},
}

// feedFetchColumns are the feeds columns schema 23 adds for polite
// fetching. retry_after is a publisher's Retry-After, which every refresh
// honors; gone marks a feed that answered 410 Gone; moved_to and
// moved_count track a permanent redirect until it has held for several
// fetches in a row.
var feedFetchColumns = []addedColumn{
	{"retry_after", "INTEGER NOT NULL DEFAULT 0 CHECK(retry_after>=0)"},
	{"gone", "INTEGER NOT NULL DEFAULT 0 CHECK(gone IN(0,1))"},
	{"moved_to", "TEXT NOT NULL DEFAULT '' CHECK(length(moved_to)<=2048)"},
	{"moved_count", "INTEGER NOT NULL DEFAULT 0 CHECK(moved_count BETWEEN 0 AND 100)"},
}

// shareLinkColumns are the instance_options columns schema 24 adds.
// outside_sharing is the owner's switch for share links: on unless the
// owner turns it off, so any member may share a story by link.
var shareLinkColumns = []addedColumn{
	{"outside_sharing", "INTEGER NOT NULL DEFAULT 1 CHECK(outside_sharing IN(0,1))"},
}

// joinUserColumns are the users columns schema 25 adds for requests to
// join (comfylib join). A row is a pending account exactly when join_nonce
// is set; it is cleared on approval. A pending account is never an owner.
// The request itself (time, message, how it came in) stays after approval
// as the record of how the member joined, with who approved it and when.
// ON DELETE SET NULL keeps a reused id from ever naming the wrong approver.
var joinUserColumns = []addedColumn{
	{"join_nonce", "TEXT CHECK(join_nonce IS NULL OR (length(join_nonce)=32 AND join_nonce NOT GLOB '*[^0-9a-f]*' AND owner=0))"},
	{"join_requested_at", "INTEGER CHECK(join_requested_at IS NULL OR join_requested_at>0)"},
	{"join_message", "TEXT NOT NULL DEFAULT '' CHECK(length(join_message)<=500)"},
	{"join_via", "TEXT NOT NULL DEFAULT '' CHECK(length(join_via)<=32)"},
	{"join_approved_at", "INTEGER CHECK(join_approved_at IS NULL OR join_approved_at>0)"},
	{"join_approved_by", "INTEGER REFERENCES users(id) ON DELETE SET NULL"},
}

// joinOptionColumns are the instance_options columns schema 25 adds: the
// owner's "Let people ask to join" switch, off unless an owner turns it on,
// and the two limits owners can change, with comfylib join's defaults and
// bounds.
// readingDashboardColumns is the owner's switch for members' reading
// history (schema 26), on unless the owner turns it off.
var readingDashboardColumns = []addedColumn{
	{"reading_dashboard", "INTEGER NOT NULL DEFAULT 1 CHECK(reading_dashboard IN(0,1))"},
}

// readingOptionColumns hold each reader's own choices (schema 27): marking
// a story read once they reach its end is on unless they turn it off.
// catalogRefreshColumns are the instance_options columns schema 29 adds:
// the owner's switch for keeping directory profiles up to date, on unless
// the owner turns it off.
var catalogRefreshColumns = []addedColumn{
	{"catalog_refresh", "INTEGER NOT NULL DEFAULT 1 CHECK(catalog_refresh IN(0,1))"},
}

// lookStoryColumns adds the links of the stories the directory check keeps.
var lookStoryColumns = []addedColumn{
	{"link", "TEXT NOT NULL DEFAULT '' CHECK(length(link)<=2048)"},
}

// interestColumns adds what a member means by an interest.
var interestColumns = []addedColumn{
	{"about", "TEXT NOT NULL DEFAULT '' CHECK(length(about)<=60)"},
}

// muteColumns are the muted_topics columns schema 38 adds. also holds the short
// and full forms of the topic. guess is the member's switch for hiding stories
// that seem to be about it, words what gives those away, named how many
// headlines named the topic when that was learned, and learned when.
var muteColumns = []addedColumn{
	{"also", "TEXT NOT NULL DEFAULT '[]' CHECK(length(also)<=2048 AND json_valid(also) AND json_type(also)='array')"},
	{"guess", "INTEGER NOT NULL DEFAULT 0 CHECK(guess IN(0,1))"},
	{"words", "TEXT NOT NULL DEFAULT '[]' CHECK(length(words)<=20480 AND json_valid(words) AND json_type(words)='array')"},
	{"named", "INTEGER NOT NULL DEFAULT 0 CHECK(named>=0)"},
	{"learned", "INTEGER NOT NULL DEFAULT 0 CHECK(learned>=0)"},
}

// wanderColumns are the instance_options columns schema 39 adds: the owner's
// switch for checking the small sites in Wander, off until they turn it on.
var wanderColumns = []addedColumn{
	{"wander_refresh", "INTEGER NOT NULL DEFAULT 0 CHECK(wander_refresh IN(0,1))"},
}

var readingOptionColumns = []addedColumn{
	{"auto_read", "INTEGER NOT NULL DEFAULT 1 CHECK(auto_read IN(0,1))"},
}

// articleCopyColumns note a fetched copy the publisher sent only part of,
// and the length the publisher gave for the whole story (schema 28).
var articleCopyColumns = []addedColumn{
	{"partial", "INTEGER NOT NULL DEFAULT 0 CHECK(partial IN(0,1))"},
	{"declared_words", "INTEGER NOT NULL DEFAULT 0 CHECK(declared_words>=0)"},
}

// feedArticleColumns keep a source's last few full-story fetch outcomes,
// one letter each, and when the last one happened, with no record of who
// fetched (schema 28).
var feedArticleColumns = []addedColumn{
	{"article_tried", "INTEGER NOT NULL DEFAULT 0 CHECK(article_tried>=0)"},
	{"article_results", "TEXT NOT NULL DEFAULT '' CHECK(length(article_results)<=5 AND replace(replace(replace(article_results,'w',''),'p',''),'x','')='')"},
}

// savedPageColumns are the entries columns schema 32 adds for web pages
// members save; see migration_v32.sql.
var savedPageColumns = []addedColumn{
	{"site", "TEXT NOT NULL DEFAULT '' CHECK(length(site)<=253)"},
	{"dropped", "INTEGER NOT NULL DEFAULT 0 CHECK(dropped>=0)"},
	{"page_date", "TEXT NOT NULL DEFAULT '' CHECK(length(page_date) IN (0,10))"},
}

// frontPageColumns are the instance_options columns schema 33 adds: the
// owner's switch for reading Hacker News and Lobsters, on unless they turn
// it off.
var frontPageColumns = []addedColumn{
	{"frontpages", "INTEGER NOT NULL DEFAULT 0 CHECK(frontpages IN(0,1))"},
}

var joinOptionColumns = []addedColumn{
	{"ask_to_join", "INTEGER NOT NULL DEFAULT 0 CHECK(ask_to_join IN(0,1))"},
	{"join_waiting_limit", "INTEGER NOT NULL DEFAULT 50 CHECK(join_waiting_limit BETWEEN 1 AND 1000)"},
	{"join_hourly_limit", "INTEGER NOT NULL DEFAULT 5 CHECK(join_hourly_limit BETWEEN 1 AND 60)"},
}

func addEpisodeColumns(tx *sql.Tx) error {
	return addMissingColumns(tx, "entries", episodeColumns)
}

// addMissingColumns adds each column the table does not have yet, so a
// migration can run again after a partial upgrade or a downgraded version.
func addMissingColumns(tx *sql.Tx, table string, columns []addedColumn) error {
	for _, column := range columns {
		var present int
		if err := tx.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name=?`, table, column.name).Scan(&present); err != nil {
			return err
		}
		if present == 0 {
			if _, err := tx.Exec("ALTER TABLE " + table + " ADD COLUMN " + column.name + " " + column.definition); err != nil {
				return err
			}
		}
	}
	return nil
}

type Store struct {
	DB        *sql.DB
	lock      *flock.Flock
	Directory string
}

func (s *Store) Close() error { return errors.Join(s.DB.Close(), s.lock.Close()) }

type User struct {
	Timezone          string `json:"-"`
	LayoutWidth       string `json:"-"`
	ID                int64
	Username          string
	Owner, GroupOptin bool
	Suspended         bool
	KeyboardShortcuts bool
	AutoFetch         bool `json:"-"`
	AutoRead          bool `json:"-"`
}
type Feed struct {
	ID        int64  `json:"id"`
	URL       string `json:"url"`
	Title     string `json:"title"`
	Category  string `json:"category"`
	ETag      string `json:"-"`
	Modified  string `json:"-"`
	Checked   int64  `json:"checked"`
	NextCheck int64  `json:"next_check,omitempty"`
	Error     string `json:"error,omitempty"`
	// MovedTo is a new address the publisher has moved the feed to
	// permanently, waiting for a subscriber or owner to accept it.
	MovedTo string `json:"-"`
	// Gone marks a feed the publisher called gone: scheduled runs and
	// readers' refreshes skip it until the owner refreshes all sources.
	Gone  bool     `json:"-"`
	Group bool     `json:"group"`
	Tags  []string `json:"tags"`
	// TrialEnds is when a trial follow ends by itself; 0 for a source
	// followed for good.
	TrialEnds int64 `json:"trial_ends,omitempty"`
}
type Filter struct {
	View, Query, Tag          string
	SearchStatus              string
	FeedID                    int64
	Page                      int
	Before                    int64
	GroupID                   int64
	CursorID, CursorPublished int64
	Reverse                   bool
	// Since and Until, when set, keep stories published in [Since, Until).
	Since, Until int64
	// Muted shows only the stories the member's muted words hide.
	Muted bool
}

// OpenStore opens the instance in dir, creating or upgrading its database. It
// makes no backup first, so it is for new, disposable and test instances.
func OpenStore(dir string) (*Store, error) {
	return openStore(dir, func(s *Store) error { return s.migrate() })
}

// OpenInstance opens an instance people use. An older database is backed up
// before anything in it changes; u says which version runs, how to go ahead
// without a backup and where to log.
func OpenInstance(ctx context.Context, dir string, u autobackup.Upgrade) (*Store, error) {
	return openStore(dir, func(s *Store) error {
		u.App, u.Directory = "tidings", filepath.Join(dir, "backups")
		u.Pending, u.Snapshot = s.pendingUpgrade, s.Snapshot
		return u.Run(ctx, func(context.Context) error { return s.migrate() })
	})
}

// pendingUpgrade names the schema of an older database. One without accounts
// has nothing in it to lose, and a restore would refuse it.
func (s *Store) pendingUpgrade(ctx context.Context) (string, error) {
	var version, tables, users int
	if err := s.DB.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return "", err
	}
	if version >= currentSchema {
		return "", nil
	}
	if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='users'").Scan(&tables); err != nil || tables == 0 {
		return "", err
	}
	if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&users); err != nil || users == 0 {
		return "", err
	}
	return strconv.Itoa(version), nil
}

func openStore(dir string, migrate func(*Store) error) (store *Store, failure error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("data directory must be accessible only by its owner (mode 0700)")
	}
	lock := flock.New(filepath.Join(dir, ".instance.lock"), flock.SetPermissions(0600))
	locked, err := lock.TryRLock()
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, errors.New("instance is locked for restore")
	}
	defer func() {
		if failure != nil {
			lock.Close()
		}
	}()
	file := filepath.Join(dir, "reader.db")
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	if err = os.Chmod(file, 0600); err != nil {
		return nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: file}).String() + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	store = &Store{DB: db, lock: lock, Directory: dir}
	if err := migrate(store); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return store, nil
}

// migrate brings the database to the current schema in one transaction.
func (s *Store) migrate() error {
	db := s.DB
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err = tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > currentSchema {
		return errors.New("database schema is newer than this application")
	}
	var fresh bool
	if version == 0 {
		if err = tx.QueryRow("SELECT NOT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='users')").Scan(&fresh); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(schema); err == nil && version < 2 {
		_, err = tx.Exec(migrationV2)
	}
	if err == nil && version < 3 {
		_, err = tx.Exec(migrationV3)
	}
	if err == nil && version < 4 {
		_, err = tx.Exec(migrationV4)
	}
	if err == nil {
		if version < 5 {
			_, err = tx.Exec(migrationV5)
		}
	}
	if err == nil && version < 6 {
		_, err = tx.Exec(migrationV6)
	}
	if err == nil && version < 7 {
		err = migrateTopicsToTags(context.Background(), tx)
	}
	if err == nil && version < 8 {
		err = twofactor.Install(context.Background(), tx)
		if err == nil {
			_, err = tx.Exec(`CREATE TRIGGER IF NOT EXISTS twofactor_invalidated_login AFTER UPDATE OF password,suspended ON users
WHEN OLD.password IS NOT NEW.password OR OLD.suspended IS NOT NEW.suspended
BEGIN
 DELETE FROM twofactor_challenges WHERE user_id=NEW.id;
 DELETE FROM twofactor_secrets WHERE user_id=NEW.id AND last_step IS NULL;
END;`)
		}
	}
	if err == nil && version < 9 {
		_, err = tx.Exec(migrationV9)
	}
	if err == nil && version < 10 {
		_, err = tx.Exec(migrationV10)
	}
	if err == nil && version < 11 {
		_, err = tx.Exec(migrationV11)
	}
	if err == nil && version < 12 {
		_, err = tx.Exec(migrationV12)
		if err == nil && !fresh {
			err = regroupRecentStories(context.Background(), tx)
		}
	}
	if err == nil && version < 13 {
		_, err = tx.Exec(migrationV13)
	}
	if err == nil && version < 14 {
		_, err = tx.Exec(migrationV14)
	}
	if err == nil && version < 15 {
		_, err = tx.Exec(migrationV15)
	}
	if err == nil && version < 16 {
		_, err = tx.Exec(migrationV16)
	}
	if err == nil && version < 17 {
		_, err = tx.Exec(migrationV17)
	}
	if err == nil && version < 18 {
		_, err = tx.Exec(migrationV18)
	}
	if err == nil && version < 19 {
		_, err = tx.Exec(migrationV19)
	}
	if err == nil && version < 20 {
		_, err = tx.Exec(migrationV20)
	}
	if err == nil && version < 21 {
		err = addEpisodeColumns(tx)
	}
	if err == nil && version < 21 {
		_, err = tx.Exec(migrationV21)
	}
	if err == nil && version < 22 {
		err = addMissingColumns(tx, "reading_tokens", readingTokenColumns)
	}
	if err == nil && version < 23 {
		err = addMissingColumns(tx, "feeds", feedFetchColumns)
	}
	if err == nil && version < 23 {
		_, err = tx.Exec(migrationV23)
	}
	if err == nil && version < 24 {
		err = addMissingColumns(tx, "instance_options", shareLinkColumns)
	}
	if err == nil && version < 24 {
		_, err = tx.Exec(migrationV24)
	}
	if err == nil && version < 25 {
		err = addMissingColumns(tx, "users", joinUserColumns)
	}
	if err == nil && version < 25 {
		err = addMissingColumns(tx, "instance_options", joinOptionColumns)
	}
	if err == nil && version < 25 {
		_, err = tx.Exec(migrationV25)
	}
	if err == nil && version < 26 {
		err = addMissingColumns(tx, "instance_options", readingDashboardColumns)
	}
	if err == nil && version < 26 {
		_, err = tx.Exec(migrationV26)
	}
	// Schema 27 regroups recent stories once with the matcher from 0.24.0,
	// which otherwise only grouped stories fetched after the upgrade. A later
	// change to how stories are matched should regroup in its own schema step.
	if err == nil && version < 27 {
		err = addMissingColumns(tx, "reading_options", readingOptionColumns)
	}
	if err == nil && version < 27 && !fresh {
		err = regroupRecentStories(context.Background(), tx)
	}
	// Schema 28 notes partial copies, and regroups recent stories once more
	// now that amounts such as "$2B" and "$2 billion" match.
	if err == nil && version < 28 {
		err = addMissingColumns(tx, "article_copies", articleCopyColumns)
	}
	if err == nil && version < 28 {
		err = addMissingColumns(tx, "feeds", feedArticleColumns)
	}
	if err == nil && version < 28 {
		_, err = tx.Exec(migrationV28)
	}
	if err == nil && version < 28 && version >= 27 && !fresh {
		err = regroupRecentStories(context.Background(), tx)
	}
	// Schema 29 keeps directory profiles on each server.
	if err == nil && version < 29 {
		err = addMissingColumns(tx, "instance_options", catalogRefreshColumns)
	}
	if err == nil && version < 29 {
		_, err = tx.Exec(migrationV29)
	}
	// Schema 30 adds trial follows.
	if err == nil && version < 30 {
		_, err = tx.Exec(migrationV30)
	}
	// Schema 31 keeps which wording each reading token was approved under.
	if err == nil && version < 31 {
		err = addMissingColumns(tx, "reading_tokens", readingTokenTermsColumns)
	}
	// Schema 32 adds web pages members save.
	if err == nil && version < 32 {
		err = addMissingColumns(tx, "entries", savedPageColumns)
	}
	if err == nil && version < 32 {
		_, err = tx.Exec(migrationV32)
	}
	// Schema 33 adds the front pages of Hacker News and Lobsters.
	if err == nil && version < 33 {
		err = addMissingColumns(tx, "instance_options", frontPageColumns)
	}
	if err == nil && version < 33 {
		_, err = tx.Exec(migrationV33)
	}
	// Schema 34 adds what members say about names.
	if err == nil && version < 34 {
		_, err = tx.Exec(migrationV34)
	}
	// Schema 35 adds the topics Tidings works out for itself.
	if err == nil && version < 35 {
		_, err = tx.Exec(migrationV35)
	}
	// Schema 36 adds the names members follow.
	if err == nil && version < 36 {
		_, err = tx.Exec(migrationV36)
	}
	// Names in headlines now help group stories, so look at recent ones again.
	if err == nil && version < 36 && version >= 28 {
		err = regroupRecentStories(context.Background(), tx)
	}
	// Schema 37 adds Worth a look. Directory feeds that have not changed would
	// never send their links, so ask for all of them again at the next check.
	if err == nil && version < 37 {
		err = addMissingColumns(tx, "catalog_profile_stories", lookStoryColumns)
	}
	if err == nil && version < 37 {
		err = addMissingColumns(tx, "saved_interests", interestColumns)
	}
	if err == nil && version < 37 {
		_, err = tx.Exec(migrationV37)
	}
	if err == nil && version < 37 {
		_, err = tx.Exec("UPDATE catalog_profiles SET etag='',modified='' WHERE etag<>'' OR modified<>''")
	}
	// Schema 38 learns abbreviations and what gives a muted topic away.
	if err == nil && version < 38 {
		err = addMissingColumns(tx, "muted_topics", muteColumns)
	}
	if err == nil && version < 38 {
		_, err = tx.Exec(migrationV38)
	}
	// Schema 39 adds checks of the small sites in Wander.
	if err == nil && version < 39 {
		err = addMissingColumns(tx, "instance_options", wanderColumns)
	}
	if err == nil && version < 39 {
		_, err = tx.Exec(migrationV39)
	}
	// Schema 40 keeps the web search services set up in Admin.
	if err == nil && version < 40 {
		_, err = tx.Exec(migrationV40)
	}
	// Schema 41 lets a share link's visitors join.
	if err == nil && version < 41 {
		err = addMissingColumns(tx, "invites", inviteLinkColumns)
	}
	if err == nil && version < 41 {
		err = addMissingColumns(tx, "instance_options", linkPlacesColumns)
	}
	if err == nil && version < 41 {
		_, err = tx.Exec(migrationV41)
	}
	if err == nil && fresh {
		err = seedCatalogCategories(context.Background(), tx)
	}
	if err == nil {
		_, err = tx.Exec(fmt.Sprintf("PRAGMA user_version=%d", currentSchema))
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return err
	}
	if err := displaytime.Initialize(context.Background(), db); err != nil {
		return err
	}
	return analytics.Initialize(context.Background(), db, time.Now())
}

// Subscriptions, including an entire OPML import, are committed together.
func (s *Store) Subscribe(ctx context.Context, uid int64, feeds []Feed, group bool) error {
	if len(feeds) > maxOPMLFeeds {
		return fmt.Errorf("import at most %d feeds at a time", maxOPMLFeeds)
	}
	for i := range feeds {
		var err error
		feeds[i].URL, err = WebURL(feeds[i].URL)
		if err != nil {
			return err
		}
		feeds[i].Tags, err = ParseTags(strings.Join(feeds[i].Tags, ","))
		if err != nil {
			return err
		}
		// An OPML folder or an old export's topic becomes the first tag.
		feeds[i].Tags, err = withTopic(feeds[i].Category, feeds[i].Tags)
		if err != nil {
			return err
		}
		// A title is text; reading it as HTML would drop "<dialog>".
		feeds[i].Title = cleanTitle(feeds[i].Title, 200)
		if feeds[i].Title == "" {
			u, _ := url.Parse(feeds[i].URL)
			feeds[i].Title = u.Hostname()
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if group {
		var owner bool
		if err = tx.QueryRowContext(ctx, "SELECT owner FROM users WHERE id=?", uid).Scan(&owner); err != nil {
			return err
		}
		if !owner {
			return errors.New("only an owner can change household sources")
		}
	}
	var count int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM feeds WHERE url<>?", savedPagesURL).Scan(&count); err != nil {
		return err
	}
	newURLs := map[string]bool{}
	for _, f := range feeds {
		var exists int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM feeds WHERE url=?", f.URL).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			newURLs[f.URL] = true
		}
	}
	if count+len(newURLs) > 2000 {
		return errors.New("instance feed limit reached (2000)")
	}
	for _, f := range feeds {
		if _, err = tx.ExecContext(ctx, "INSERT INTO feeds(url,title) VALUES(?,?) ON CONFLICT(url) DO NOTHING", f.URL, f.Title); err != nil {
			return err
		}
		var existed int
		table := "SELECT count(*) FROM subscriptions s JOIN feeds f ON f.id=s.feed_id WHERE s.user_id=? AND f.url=?"
		params := []any{uid, f.URL}
		if group {
			table = "SELECT count(*) FROM group_feeds s JOIN feeds f ON f.id=s.feed_id WHERE f.url=?"
			params = []any{f.URL}
		}
		if err = tx.QueryRowContext(ctx, table, params...).Scan(&existed); err != nil {
			return err
		}
		if group {
			_, err = tx.ExecContext(ctx, "INSERT INTO group_feeds(feed_id) SELECT id FROM feeds WHERE url=? ON CONFLICT(feed_id) DO NOTHING", f.URL)
		} else {
			_, err = tx.ExecContext(ctx, "INSERT INTO subscriptions(user_id,feed_id) SELECT ?,id FROM feeds WHERE url=? ON CONFLICT(user_id,feed_id) DO NOTHING", uid, f.URL)
		}
		if err != nil {
			return err
		}
		var fid int64
		if err = tx.QueryRowContext(ctx, "SELECT id FROM feeds WHERE url=?", f.URL).Scan(&fid); err != nil {
			return err
		}
		if existed == 0 {
			if err = writeTags(ctx, tx, uid, fid, f.Tags, group); err != nil {
				return err
			}
		}
		// A trial never replaces a subscription the member already has, and
		// following a source on trial keeps it.
		switch {
		case group:
		case f.TrialEnds == 0:
			_, err = keepTrial(ctx, tx, uid, fid)
		case existed == 0:
			err = startTrial(ctx, tx, uid, fid, f.TrialEnds)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Feeds(ctx context.Context, uid int64, group bool) ([]Feed, error) {
	return feedList(ctx, s.DB, uid, group)
}

func feedList(ctx context.Context, db queryer, uid int64, group bool) ([]Feed, error) {
	q := "SELECT f.id,f.url,f.title,f.etag,f.modified,f.checked,f.next_check,f.gone,f.error," + movedSuggestion + "," + trialEnds + ",(SELECT json_group_array(tag) FROM (SELECT tag FROM subscription_tags t WHERE t.user_id=s.user_id AND t.feed_id=f.id ORDER BY t.position,t.tag)) FROM feeds f JOIN subscriptions s ON s.feed_id=f.id WHERE s.user_id=? ORDER BY f.title,f.id"
	args := []any{uid}
	if group {
		q = "SELECT f.id,f.url,f.title,f.etag,f.modified,f.checked,f.next_check,f.gone,f.error," + movedSuggestion + ",0,(SELECT json_group_array(tag) FROM (SELECT tag FROM household_tags t WHERE t.feed_id=f.id ORDER BY t.position,t.tag)) FROM feeds f JOIN group_feeds g ON g.feed_id=f.id ORDER BY f.title,f.id"
		args = nil
	}
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Feed{}
	for rows.Next() {
		var f Feed
		f.Group = group
		var tags string
		if err = rows.Scan(&f.ID, &f.URL, &f.Title, &f.ETag, &f.Modified, &f.Checked, &f.NextCheck, &f.Gone, &f.Error, &f.MovedTo, &f.TrialEnds, &tags); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(tags), &f.Tags); err != nil {
			return nil, err
		}
		// Exports name the first tag as the category, so earlier versions
		// that still use topics import the same organization.
		if len(f.Tags) > 0 {
			f.Category = f.Tags[0]
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

const visible = `((e.import_owner IS NULL OR e.import_owner=st.user_id) AND (EXISTS(SELECT 1 FROM subscriptions sub WHERE sub.user_id=? AND sub.feed_id=e.feed_id) OR EXISTS(SELECT 1 FROM group_feeds g JOIN users u ON u.id=? WHERE u.group_optin=1 AND g.feed_id=e.feed_id)))`

// storiesMarked selects the stories one member saved or skipped, using the
// partial indexes schema 23 adds. mark is "saved" or "skipped".
func storiesMarked(mark string) string {
	return "SELECT entry_id FROM states WHERE user_id=? AND " + mark + "=1"
}

// notMarked repeats a states check in a form SQLite tests before the costly
// story-version and mute rules. Terms on the LEFT JOINed states row run only
// after the rules that read just the story, so without this every visible
// story paid for those rules even when the member had already read it.
func notMarked(condition string) string {
	return "NOT EXISTS (SELECT 1 FROM states own WHERE own.user_id=? AND own.entry_id=e.id AND (own." + condition + "))"
}

// visibleFeeds lists the sources whose stories a member can read: their own
// subscriptions and, if they joined the household table, its sources. It is
// a prefilter; visible still decides.
const visibleFeeds = `SELECT feed_id FROM subscriptions WHERE user_id=? UNION ALL SELECT g.feed_id FROM group_feeds g JOIN users u ON u.id=? WHERE u.group_optin=1`

func entryWhere(uid int64, f Filter) (string, []any) {
	// visibleByFeeds says what visible says, but tests the member's sources
	// as one list computed once per query instead of two lookups per story;
	// on a long history most stories fail here, before the states lookup and
	// rule checks run. The unary plus keeps the planner reading by date.
	where := `((e.import_owner IS NULL OR e.import_owner=st.user_id) AND +e.feed_id IN (` + visibleFeeds + `))`
	args := []any{uid, uid}
	// Search includes any story that the reader can open.
	switch f.View {
	case storySearchView:
		where = "(" + where + " OR coalesce(st.saved,0)=1)"
	case "saved":
		// Start from the member's saved states, not every story by date.
		where = "e.id IN (" + storiesMarked("saved") + ")"
		args = []any{uid}
	case "skipped":
		where += " AND e.id IN (" + storiesMarked("skipped") + ")"
		args = append(args, uid)
	case sourceReviewView:
		where += " AND coalesce(st.skipped,0)=0"
	case "unread", "", interestView:
		where += " AND coalesce(st.read,0)=0 AND coalesce(st.skipped,0)=0 AND " + notMarked("read=1 OR own.skipped=1")
		args = append(args, uid)
		where, args = withoutHandledStoryVersions(where, args, uid, true)
	default:
		where += " AND coalesce(st.skipped,0)=0 AND " + notMarked("skipped=1")
		args = append(args, uid)
		where, args = withoutHandledStoryVersions(where, args, uid, false)
	}
	switch f.View {
	case storySearchView, "saved", "skipped":
	default:
		if f.Muted {
			where += " AND " + keywordMuted
			args = append(args, uid)
		} else {
			where += " AND NOT " + storyMuted + " AND NOT " + keywordMuted
			args = append(args, uid, uid, uid, uid, uid, uid)
		}
		if f.View == sourceReviewView {
			// Only sources with keep phrases can have unclear stories.
			where += " AND e.feed_id IN (SELECT feed_id FROM source_keeps WHERE user_id=? AND phrases<>'[]') AND " + outsideSourceKeeps
			args = append(args, uid)
		} else {
			where += " AND NOT " + outsideSourceKeeps
		}
		args = append(args, uid)
	}
	if f.View == "group" {
		where += " AND EXISTS(SELECT 1 FROM group_feeds g WHERE g.feed_id=e.feed_id)"
	}
	if f.View == storySearchView {
		where, args = storyQueryWhere(where, args, f.Query, uid)
		where += storyStatusClause(f.SearchStatus)
		if f.SearchStatus == "saved" || f.SearchStatus == "skipped" {
			where += " AND e.id IN (" + storiesMarked(f.SearchStatus) + ")"
			args = append(args, uid)
		}
	} else if f.Query != "" {
		where += " AND instr(lower(e.title || ' ' || e.body),lower(?))>0"
		args = append(args, f.Query)
	}
	if f.FeedID > 0 {
		where += " AND e.feed_id=?"
		args = append(args, f.FeedID)
	}
	if f.Tag != "" {
		where += ` AND +e.feed_id IN (SELECT feed_id FROM subscription_tags WHERE user_id=? AND tag=? UNION ALL SELECT feed_id FROM household_tags WHERE tag=?)`
		args = append(args, uid, f.Tag, f.Tag)
		where += ` AND (EXISTS(SELECT 1 FROM subscription_tags t WHERE t.user_id=? AND t.feed_id=e.feed_id AND t.tag=?) OR EXISTS(SELECT 1 FROM household_tags t JOIN users u ON u.id=? WHERE u.group_optin=1 AND t.feed_id=e.feed_id AND t.tag=?))`
		args = append(args, uid, f.Tag, uid, f.Tag)
	}
	if f.GroupID > 0 {
		where += " AND +e.feed_id IN (" + groupFeedCandidates + ") AND " + groupMatch
		args = append(args, f.GroupID, f.GroupID, f.GroupID, f.GroupID, uid, uid)
	}
	if f.Since > 0 {
		where += " AND e.published>=?"
		args = append(args, f.Since)
	}
	if f.Until > 0 {
		where += " AND e.published<?"
		args = append(args, f.Until)
	}
	if f.Before > 0 {
		where += " AND e.id<=?"
		args = append(args, f.Before)
	}
	if f.CursorID > 0 {
		op := "<"
		if f.Reverse {
			op = ">"
		}
		where += " AND (e.published,e.id)" + op + "(?,?)"
		args = append(args, f.CursorPublished, f.CursorID)
	}
	return where, args
}

func (s *Store) Entries(ctx context.Context, uid int64, f Filter) ([]Entry, bool, error) {
	if f.View == storySearchView && f.Query == "" {
		return nil, false, nil
	}
	if f.View == interestView {
		entries, err := s.recommendations(ctx, uid, f, time.Now())
		if err == nil {
			err = s.attachSourceFetchLabels(ctx, entries)
		}
		return entries, false, err
	}
	q, params := entriesQuery(uid, f)
	rows, err := s.DB.QueryContext(ctx, q, params...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var versions string
		if err = rows.Scan(&e.ID, &e.FeedID, &e.Key, &e.Title, &e.URL, &e.Body, &e.BodyHTML, &e.ImageURL, &e.Published, &e.Read, &e.Saved, &e.Skipped, &e.Source, &e.Category, &versions, &e.SavedPage, &e.PageDate); err != nil {
			return nil, false, err
		}
		if err = decodeStoryVersions(&e, versions); err != nil {
			return nil, false, err
		}
		out = append(out, e)
	}
	more := len(out) > 30
	if more {
		out = out[:30]
	}
	if f.Reverse && f.CursorID > 0 {
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		// There are older stories beyond a reverse cursor's result: the page
		// from which the reader followed Previous.
		more = len(out) > 0
	}
	if err = rows.Err(); err != nil {
		return nil, false, err
	}
	rows.Close()
	return out, more, s.attachSourceFetchLabels(ctx, out)
}

// entriesQuery builds the query for one page of a reading shelf. It is
// separate from Entries so the scale test can explain its plan.
func entriesQuery(uid int64, f Filter) (string, []any) {
	where, args := entryWhere(uid, f)
	order := "DESC"
	offset := f.Page * 30
	if f.CursorID > 0 {
		offset = 0
		if f.Reverse {
			order = "ASC"
		}
	}
	versions, versionJoin := "'[]'", ""
	var params, versionArgs []any
	if f.View != "saved" && f.View != "skipped" && f.View != sourceReviewView {
		var peers string
		peers, versionArgs = storyVersionPeers(uid, f)
		versions, versionJoin = otherStoryVersions(peers), " JOIN entries cand ON cand.id=e.id"
		where += " AND NOT EXISTS (" + newerStoryVersion(peers) + ")"
		args = append(args, versionArgs...)
	}
	read := `coalesce(st.read,0)`
	if f.View == "all" || f.View == "group" {
		read = `(` + read + ` OR ` + storyVersionHasState("marker.read=1") + `)`
		params = append(params, uid, uid, uid)
	}
	q := `SELECT e.id,e.feed_id,coalesce(nullif(e.original_key,''),e.key),e.title,e.url,e.body,e.body_html,e.image_url,e.published,` + read + `,coalesce(st.saved,0),coalesce(st.skipped,0),` + storySource + `,coalesce((SELECT t.tag FROM subscription_tags t WHERE t.user_id=? AND t.feed_id=e.feed_id ORDER BY t.position,t.tag LIMIT 1),(SELECT t.tag FROM household_tags t WHERE t.feed_id=e.feed_id ORDER BY t.position,t.tag LIMIT 1),''),
	  ` + versions + `,e.site<>'',e.page_date FROM entries e JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=?` + versionJoin + ` WHERE ` + where + ` ORDER BY e.published ` + order + `,e.id ` + order + ` LIMIT 31 OFFSET ?`
	// Placeholders run: read, first tag, other versions, states join, filters.
	params = append(params, uid)
	params = append(params, versionArgs...)
	params = append(params, uid)
	params = append(params, args...)
	params = append(params, offset)
	return q, params
}

type entryQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Store) Entry(ctx context.Context, uid, id int64) (Entry, error) {
	return readEntry(ctx, s.DB, uid, id)
}

func readEntry(ctx context.Context, db entryQueryer, uid, id int64) (Entry, error) {
	var e Entry
	var topics string
	// A story sent by another member is readable on its own; ViaShare tells
	// the story page not to offer controls that reach the rest of its source.
	q := `SELECT e.id,e.feed_id,coalesce(nullif(e.original_key,''),e.key),e.title,e.url,e.body,e.body_html,e.image_url,e.published,coalesce(st.read,0),coalesce(st.saved,0),coalesce(st.skipped,0),` + storySource + `, ` + topicsFor(uid) + `,` + topicsBy(uid) + `,NOT (` + visible + ` OR coalesce(st.saved,0)=1 OR coalesce(` + ownPage + `,0)),e.audio_url,e.audio_type,e.audio_duration,e.site<>'',e.page_date FROM entries e JOIN feeds f ON f.id=e.feed_id LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=? WHERE e.id=? AND ` + readableStory
	err := db.QueryRowContext(ctx, q, uid, uid, uid, id, uid, uid, uid).Scan(&e.ID, &e.FeedID, &e.Key, &e.Title, &e.URL, &e.Body, &e.BodyHTML, &e.ImageURL, &e.Published, &e.Read, &e.Saved, &e.Skipped, &e.Source, &topics, &e.TopicsBy, &e.ViaShare, &e.AudioURL, &e.AudioType, &e.AudioDuration, &e.SavedPage, &e.PageDate)
	if err == nil {
		e.Topics = decodeTopics(topics)
		var body, rich string
		var partial bool
		var declared int
		copyErr := db.QueryRowContext(ctx, "SELECT body,body_html,partial,declared_words FROM article_copies WHERE user_id=? AND entry_id=?", uid, id).Scan(&body, &rich, &partial, &declared)
		if copyErr == nil {
			e.articleBlocked = isArticleDenial(body)
			if !e.articleBlocked {
				e.Body, e.BodyHTML, e.FullStory = body, rich, true
				e.PartialStory, e.DeclaredWords = partial, declared
			}
		} else if copyErr != sql.ErrNoRows {
			return Entry{}, copyErr
		}
		e.URL = CleanArticleURL(e.URL)
	}
	return e, err
}

// stateFields are the per-member markers a reader can toggle.
var stateFields = map[string]bool{"read": true, "saved": true, "skipped": true}

func (s *Store) SetState(ctx context.Context, uid, id int64, field string, value bool) error {
	if !stateFields[field] {
		return errors.New("unknown reading state")
	}
	// The authorization and state write use one SQLite statement. Saving a
	// skipped story brings it back: saving also clears the skip.
	update := field + `=excluded.` + field
	unskip := ""
	if field == "saved" && value {
		update += ",skipped=0"
		unskip = ",skipped"
	}
	values := "?"
	if unskip != "" {
		values = "?,0"
	}
	q := `INSERT INTO states(user_id,entry_id,` + field + unskip + `) SELECT ?,e.id,` + values + ` FROM entries e LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=? WHERE e.id=? AND ` + readableStory + ` ON CONFLICT(user_id,entry_id) DO UPDATE SET ` + update
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, q, uid, value, uid, id, uid, uid, uid)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	if field == "read" && !value {
		if err := markStoryVersionsUnread(ctx, tx, uid, id); err != nil {
			return err
		}
	}
	now := time.Now()
	if err := recordReading(ctx, tx, uid, id, field, value, now); err != nil {
		return err
	}
	if field == "saved" {
		// A saved page is deleted a while after it leaves the shelf.
		dropped := now.Unix()
		if value {
			dropped = 0
		}
		if _, err := tx.ExecContext(ctx, `UPDATE entries SET dropped=? WHERE id=? AND import_owner=? AND site<>''`, dropped, id, uid); err != nil {
			return err
		}
	}
	if field == "saved" && value {
		// Saving brought a skipped story back.
		if err := recordReading(ctx, tx, uid, id, readingSkipped, false, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) MarkPage(ctx context.Context, uid int64, ids []int64) error {
	return s.markPage(ctx, uid, ids, false)
}

func (s *Store) markPage(ctx context.Context, uid int64, ids []int64, includeVersions bool) error {
	if len(ids) > 30 {
		return errors.New("mark at most one page at a time")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		res, e := tx.ExecContext(ctx, `INSERT INTO states(user_id,entry_id,read) SELECT ?,e.id,1 FROM entries e LEFT JOIN states st ON st.entry_id=e.id AND st.user_id=? WHERE e.id=? AND (`+visible+` OR coalesce(st.saved,0)=1) ON CONFLICT(user_id,entry_id) DO UPDATE SET read=1`, uid, uid, id, uid, uid)
		if e != nil {
			return e
		}
		n, e := res.RowsAffected()
		if e != nil {
			return e
		}
		if n == 0 {
			return sql.ErrNoRows
		}
		// Only the stories on the page count as read in the history, not
		// the versions marked along with them.
		if e := recordReading(ctx, tx, uid, id, readingRead, true, time.Now()); e != nil {
			return e
		}
	}
	if includeVersions && len(ids) > 0 {
		if err := markStoryVersionsRead(ctx, tx, uid, ids); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// followPermanentMove tracks a source whose fetches end, through permanent
// redirects only, at the same public address. After movedChecks fetches in a
// row it moves the source there itself only when the new address is on the
// same site: the same host, an http to https upgrade, or a www. prefix added
// or dropped. Any other address is kept as a suggestion that a subscriber,
// or an owner for a household source, can accept with moveSource. A fetch
// without such a move clears the suggestion.
func followPermanentMove(ctx context.Context, tx *sql.Tx, id int64, target string) error {
	if target == "" || !cleanWebAddress(target) {
		_, err := tx.ExecContext(ctx, `UPDATE feeds SET moved_to='',moved_count=0 WHERE id=? AND (moved_to<>'' OR moved_count<>0)`, id)
		return err
	}
	var current, movedTo string
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT url,moved_to,moved_count FROM feeds WHERE id=?`, id).Scan(&current, &movedTo, &count); err != nil {
		return err
	}
	if target == current {
		_, err := tx.ExecContext(ctx, `UPDATE feeds SET moved_to='',moved_count=0 WHERE id=?`, id)
		return err
	}
	if movedTo != target {
		count = 0
	}
	count = min(count+1, movedChecks)
	if count < movedChecks || !sameSite(current, target) {
		_, err := tx.ExecContext(ctx, `UPDATE feeds SET moved_to=?,moved_count=? WHERE id=?`, target, count, id)
		return err
	}
	return relocateSource(ctx, tx, id, target, sourceEveryone)
}

// sameSite reports whether a permanent move from one cleaned address to
// another stays with the same publisher: the same host, or the same host
// with a www. prefix added or dropped, and never from https to http.
func sameSite(from, to string) bool {
	a, errA := url.Parse(from)
	b, errB := url.Parse(to)
	if errA != nil || errB != nil || a.User != nil || b.User != nil || a.Port() != "" || b.Port() != "" {
		return false
	}
	if a.Scheme == "https" && b.Scheme != "https" {
		return false
	}
	hostA := strings.TrimSuffix(strings.ToLower(a.Hostname()), ".")
	hostB := strings.TrimSuffix(strings.ToLower(b.Hostname()), ".")
	return hostA != "" && strings.TrimPrefix(hostA, "www.") == strings.TrimPrefix(hostB, "www.") && strings.Count(strings.TrimPrefix(hostA, "www."), ".") >= 1
}

// sourceScope says whose use of a source relocateSource moves.
type sourceScope struct {
	everyone  bool
	member    int64
	household bool
}

var sourceEveryone = sourceScope{everyone: true}

// relocateSource moves a source to a new address inside the caller's
// transaction. When the source row is used only within the scope and no
// other row has the address, the row itself changes address and keeps its
// stories. Otherwise the subscriptions, household listing, tags, rules and
// group memberships in the scope move to the row for the new address,
// created if needed; stories already fetched stay with the old row. Either
// way the new address starts again without a title or validators, so its
// next fetch is a fresh one.
func relocateSource(ctx context.Context, tx *sql.Tx, id int64, target string, scope sourceScope) error {
	var targetID int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM feeds WHERE url=?`, target).Scan(&targetID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	u, _ := url.Parse(target)
	fresh := u.Hostname()
	if targetID == 0 {
		var others int
		if err := tx.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM subscriptions WHERE feed_id=?1 AND NOT (?2 AND user_id=?3)) +
 (SELECT count(*) FROM group_feeds WHERE feed_id=?1 AND NOT ?4)`, id, !scope.everyone && !scope.household, scope.member, scope.household).Scan(&others); err != nil {
			return err
		}
		if scope.everyone || others == 0 {
			_, err := tx.ExecContext(ctx, `UPDATE feeds SET url=?,title=?,etag='',modified='',moved_to='',moved_count=0,next_check=0,retry_after=0,gone=0,failures=0,error='' WHERE id=?`, target, fresh, id)
			return err
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO feeds(url,title) VALUES(?,?) RETURNING id`, target, fresh).Scan(&targetID); err != nil {
			return err
		}
	}
	if targetID == id {
		return nil
	}
	members, household := []int64{}, scope.household || scope.everyone
	if scope.everyone {
		rows, err := tx.QueryContext(ctx, `SELECT user_id FROM subscriptions WHERE feed_id=?`, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var member int64
			if err := rows.Scan(&member); err != nil {
				return errors.Join(err, rows.Close())
			}
			members = append(members, member)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
	} else if !scope.household {
		members = append(members, scope.member)
	}
	for _, member := range members {
		if err := moveTrial(ctx, tx, member, id, targetID); err != nil {
			return err
		}
		for _, q := range []string{
			`INSERT INTO subscriptions(user_id,feed_id,category) SELECT user_id,?2,category FROM subscriptions WHERE user_id=?1 AND feed_id=?3 ON CONFLICT(user_id,feed_id) DO NOTHING`,
			`INSERT OR IGNORE INTO subscription_tags(user_id,feed_id,tag,position) SELECT user_id,?2,tag,position FROM subscription_tags WHERE user_id=?1 AND feed_id=?3 AND NOT EXISTS(SELECT 1 FROM subscription_tags WHERE user_id=?1 AND feed_id=?2)`,
			`INSERT OR IGNORE INTO source_mutes(user_id,feed_id,phrases) SELECT user_id,?2,phrases FROM source_mutes WHERE user_id=?1 AND feed_id=?3`,
			`INSERT OR IGNORE INTO source_keeps(user_id,feed_id,phrases) SELECT user_id,?2,phrases FROM source_keeps WHERE user_id=?1 AND feed_id=?3`,
			`INSERT OR IGNORE INTO feed_group_members(group_id,feed_id) SELECT m.group_id,?2 FROM feed_group_members m JOIN feed_groups g ON g.id=m.group_id WHERE g.user_id=?1 AND m.feed_id=?3`,
			`DELETE FROM feed_group_members WHERE feed_id=?3 AND group_id IN (SELECT id FROM feed_groups WHERE user_id=?1)`,
			`DELETE FROM subscriptions WHERE user_id=?1 AND feed_id=?3`,
		} {
			if _, err := tx.ExecContext(ctx, q, member, targetID, id); err != nil {
				return err
			}
		}
	}
	if household {
		for _, q := range []string{
			`INSERT INTO group_feeds(feed_id,category) SELECT ?1,category FROM group_feeds WHERE feed_id=?2 ON CONFLICT(feed_id) DO NOTHING`,
			`INSERT OR IGNORE INTO household_tags(feed_id,tag,position) SELECT ?1,tag,position FROM household_tags WHERE feed_id=?2 AND NOT EXISTS(SELECT 1 FROM household_tags WHERE feed_id=?1)`,
			`INSERT OR IGNORE INTO feed_group_members(group_id,feed_id) SELECT m.group_id,?1 FROM feed_group_members m JOIN feed_groups g ON g.id=m.group_id WHERE g.user_id IS NULL AND m.feed_id=?2`,
			`DELETE FROM feed_group_members WHERE feed_id=?2 AND group_id IN (SELECT id FROM feed_groups WHERE user_id IS NULL)`,
			`DELETE FROM group_feeds WHERE feed_id=?2`,
		} {
			if _, err := tx.ExecContext(ctx, q, targetID, id); err != nil {
				return err
			}
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE feeds SET moved_to='',moved_count=0 WHERE id=?`, id)
	return err
}

// movedSuggestion is a source's suggested new address once its permanent
// redirect has held for movedChecks fetches, and ” before that.
var movedSuggestion = fmt.Sprintf("CASE WHEN f.moved_count>=%d THEN f.moved_to ELSE '' END", movedChecks)

// errNoMove means a source has no confirmed permanent move to accept.
var errNoMove = errors.New("this source has no new address to move to")

// moveSource accepts a source's suggested new address for one member's
// subscription, or for the household listing when household is set and the
// member is an owner.
func (s *Store) moveSource(ctx context.Context, user User, id int64, household bool) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var target string
	var count int
	q := `SELECT f.moved_to,f.moved_count FROM feeds f JOIN subscriptions s ON s.feed_id=f.id AND s.user_id=? WHERE f.id=?`
	args := []any{user.ID, id}
	if household {
		if !user.Owner {
			return sql.ErrNoRows
		}
		q = `SELECT f.moved_to,f.moved_count FROM feeds f JOIN group_feeds g ON g.feed_id=f.id WHERE f.id=? AND EXISTS(SELECT 1 FROM users WHERE id=? AND owner=1)`
		args = []any{id, user.ID}
	}
	if err := tx.QueryRowContext(ctx, q, args...).Scan(&target, &count); err != nil {
		return err
	}
	if target == "" || count < movedChecks || !cleanWebAddress(target) {
		return errNoMove
	}
	if err := relocateSource(ctx, tx, id, target, sourceScope{member: user.ID, household: household}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ApplyFetch(ctx context.Context, f Feed, r FetchResult) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var newStories []followCandidate
	var fetchedBefore bool
	if err = tx.QueryRowContext(ctx, `SELECT checked>0 FROM feeds WHERE id=?`, f.ID).Scan(&fetchedBefore); err != nil {
		return err
	}
	if !r.Unchanged {
		// Imported private copies are rare; when a source has none, the
		// statements that move them onto the publisher's stories are skipped.
		var restored bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM entries WHERE import_owner IS NOT NULL AND feed_id=?)`, f.ID).Scan(&restored); err != nil {
			return err
		}
		incoming := incomingKeys(r.Feed.Entries)
		for _, e := range r.Feed.Entries {
			var exists int
			if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM entries WHERE feed_id=? AND key=?", f.ID, e.Key).Scan(&exists); err != nil {
				return err
			}
			if exists == 0 {
				adopted, err := adoptLegacyEntry(ctx, tx, f.ID, e, incoming)
				if err != nil {
					return err
				}
				if adopted {
					exists = 1
				}
			}
			var id int64
			err = tx.QueryRowContext(ctx, `INSERT INTO entries(feed_id,key,title,url,body,body_html,image_url,published,audio_url,audio_type,audio_duration) VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(feed_id,key) DO UPDATE SET title=excluded.title,url=excluded.url,body=excluded.body,body_html=excluded.body_html,image_url=excluded.image_url,audio_url=excluded.audio_url,audio_type=excluded.audio_type,audio_duration=excluded.audio_duration WHERE entries.import_owner IS NULL RETURNING id`, f.ID, e.Key, e.Title, e.URL, e.Body, e.BodyHTML, e.ImageURL, e.Published, e.AudioURL, e.AudioType, e.AudioDuration).Scan(&id)
			if err == sql.ErrNoRows {
				continue
			}
			if err != nil {
				return err
			}
			if exists == 0 {
				body := e.Body
				if len(body) > 2000 {
					body = body[:2000]
				}
				newStories = append(newStories, followCandidate{id: id, published: e.Published, url: e.URL, title: e.Title, body: body})
			}
			if exists != 0 || len(e.Topics) != 0 {
				if err = saveStoryTopics(ctx, tx, id, e.Topics); err != nil {
					return err
				}
			}
			if err = guessStoryTopics(ctx, tx, id, e); err != nil {
				return err
			}

			if !restored {
				continue
			}
			// When the publisher later supplies a restored story, move the
			// reader's markers and private copy onto the canonical entry.
			// Existing canonical markers and copies take precedence.
			if _, err = tx.ExecContext(ctx, `INSERT INTO states(user_id,entry_id,read,saved,skipped)
              SELECT st.user_id,real.id,st.read,st.saved,st.skipped FROM entries own
              JOIN states st ON st.entry_id=own.id AND st.user_id=own.import_owner
              JOIN entries real ON real.feed_id=own.feed_id AND real.key=own.original_key AND real.url=own.url AND real.import_owner IS NULL
              WHERE own.feed_id=? AND own.original_key=? AND own.url=?
              ON CONFLICT(user_id,entry_id) DO NOTHING`, f.ID, e.Key, e.URL); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO reading_events(user_id,entry_id,kind,at)
              SELECT r.user_id,real.id,r.kind,r.at FROM entries own
              JOIN reading_events r ON r.entry_id=own.id AND r.user_id=own.import_owner
              JOIN entries real ON real.feed_id=own.feed_id AND real.key=own.original_key AND real.url=own.url AND real.import_owner IS NULL
              WHERE own.feed_id=? AND own.original_key=? AND own.url=?
              ON CONFLICT(user_id,entry_id,kind) DO NOTHING`, f.ID, e.Key, e.URL); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO article_copies(user_id,entry_id,body,body_html,fetched,partial,declared_words)
              SELECT c.user_id,real.id,c.body,c.body_html,c.fetched,c.partial,c.declared_words FROM entries own
              JOIN article_copies c ON c.entry_id=own.id AND c.user_id=own.import_owner
              JOIN entries real ON real.feed_id=own.feed_id AND real.key=own.original_key AND real.url=own.url AND real.import_owner IS NULL
              WHERE own.feed_id=? AND own.original_key=? AND own.url=?
              ON CONFLICT(user_id,entry_id) DO NOTHING`, f.ID, e.Key, e.URL); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE OR IGNORE followed_stories SET seed_id=? WHERE seed_id IN (
 SELECT id FROM entries WHERE import_owner IS NOT NULL AND feed_id=? AND original_key=? AND url=?
 )`, id, f.ID, e.Key, e.URL); err != nil {
				return err
			}
			if err = moveRestoredStoryData(ctx, tx, id, f.ID, e.Key, e.URL); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `DELETE FROM entries WHERE import_owner IS NOT NULL AND feed_id=? AND original_key=? AND url=? AND EXISTS(SELECT 1 FROM entries real WHERE real.feed_id=entries.feed_id AND real.key=entries.original_key AND real.url=entries.url AND real.import_owner IS NULL)`, f.ID, e.Key, e.URL); err != nil {
				return err
			}
		}
		// Grouping compares new stories with recent ones; a fetch that adds
		// nothing has nothing new to group.
		if len(newStories) > 0 {
			if err = recentStoryGroups(ctx, tx, f.ID); err != nil {
				return err
			}
		}
		if err := guessNewStories(ctx, tx, f.ID, newStories); err != nil {
			return err
		}
		if err := recordStoryFollowUpdates(ctx, tx, f.ID, newStories, time.Now()); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE feeds SET title=?,etag=?,modified=? WHERE id=?`, r.Feed.Title, r.ETag, r.Modified, f.ID)
		if err != nil {
			return err
		}
	}
	check := feedCheck{At: time.Now(), Outcome: checkUnchanged, Status: r.Status, Items: len(r.Feed.Entries), Added: len(newStories),
		Skipped: r.Feed.Skipped, Bytes: r.Bytes, Took: r.Took}
	switch {
	case r.Unchanged:
		check.Outcome = checkNotModified
	case len(newStories) > 0:
		check.Outcome = checkNew
	}
	// Stories re-listed under new keys are not new for scheduling.
	fresh, err := freshStories(ctx, tx, f.ID, newStories)
	if err != nil {
		return err
	}
	check.Gap = !r.Unchanged && possibleGap(fetchedBefore, check.Items, fresh)
	if err = recordFeedCheck(ctx, tx, f.ID, check); err != nil {
		return err
	}
	err = saveSchedule(ctx, tx, f.ID, fresh, r.NotBefore, check.Gap)
	if err != nil {
		return err
	}
	if err = followPermanentMove(ctx, tx, f.ID, r.MovedTo); err != nil {
		return err
	}
	return tx.Commit()
}

// RefreshFeeds lists every source a refresh by uid, or of all sources,
// could check, whether or not it is due.
func (s *Store) RefreshFeeds(ctx context.Context, uid int64, all bool) ([]Feed, error) {
	return refreshFeeds(ctx, s.DB, uid, all, true, time.Now())
}

// refreshFeeds lists the sources a refresh may check. A scheduled run
// (scheduled with all) lists only due sources that may be fetched now,
// most overdue first and at most scheduledPerRun of them.
func refreshFeeds(ctx context.Context, db queryer, uid int64, all, forced bool, now time.Time) ([]Feed, error) {
	q := `SELECT f.id,f.url,f.title,f.etag,f.modified FROM feeds f WHERE EXISTS(SELECT 1 FROM subscriptions s WHERE s.feed_id=f.id AND s.user_id=?) OR EXISTS(SELECT 1 FROM group_feeds g JOIN users u ON u.id=? WHERE g.feed_id=f.id AND (u.owner=1 OR u.group_optin=1))`
	args := []any{uid, uid}
	if all {
		q = `SELECT f.id,f.url,f.title,f.etag,f.modified FROM feeds f WHERE (EXISTS(SELECT 1 FROM subscriptions s WHERE s.feed_id=f.id) OR EXISTS(SELECT 1 FROM group_feeds g WHERE g.feed_id=f.id))`
		args = nil
		if !forced {
			// A time more than maxPoll ahead was never set by a schedule,
			// which stays within maxPoll; it was written while the clock ran
			// ahead, so the source is due rather than stuck until then.
			q += ` AND (f.next_check<=?1 OR f.next_check>?2) AND (f.retry_after<=?1 OR f.retry_after>?2) AND f.gone=0 ORDER BY CASE WHEN f.next_check>?2 THEN 0 ELSE f.next_check END,f.id LIMIT ?3`
			args = []any{now.Unix(), now.Add(maxPoll).Unix(), scheduledPerRun}
		}
	}
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Feed
	for rows.Next() {
		var f Feed
		if err = rows.Scan(&f.ID, &f.URL, &f.Title, &f.ETag, &f.Modified); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) Unsubscribe(ctx context.Context, uid, id int64, group bool) error {
	q := "DELETE FROM subscriptions WHERE user_id=? AND feed_id=?"
	args := []any{uid, id}
	if group {
		q = "DELETE FROM group_feeds WHERE feed_id=? AND EXISTS(SELECT 1 FROM users WHERE id=? AND owner=1)"
		args = []any{id, uid}
	}
	_, err := s.DB.ExecContext(ctx, q, args...)
	return err
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type Export struct {
	StorySources []Feed      `json:"story_sources,omitempty"`
	Version      int         `json:"version"`
	Username     string      `json:"username"`
	GroupOptin   bool        `json:"group_optin"`
	Feeds        []Feed      `json:"feeds"`
	GroupFeeds   []Feed      `json:"household_feeds,omitempty"`
	Stories      []Entry     `json:"stories"`
	Groups       []FeedGroup `json:"feed_groups"`
	// Stories passed between members. They name other members, so a personal
	// import reads them but never recreates them.
	SharedWithYou []sharedExport `json:"shared_with_you,omitempty"`
	YouShared     []sharedExport `json:"you_shared,omitempty"`
	// Links the member made to share stories outside the household, without
	// their tokens. A personal import reads them but never recreates them.
	ShareLinks []shareLinkExport `json:"share_links,omitempty"`
	// Private highlights, tied to stories by source ID and story key.
	Highlights []highlightExport `json:"highlights,omitempty"`
	// Podcast listening positions and the chosen playback speed in percent.
	Listening      []listeningExport `json:"listening,omitempty"`
	ListeningSpeed int               `json:"listening_speed,omitempty"`
}

func (s *Store) Export(ctx context.Context, u User) (Export, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Export{}, err
	}
	defer tx.Rollback()
	out := Export{Version: 1, Username: u.Username, GroupOptin: u.GroupOptin, Stories: []Entry{}}
	out.Feeds, err = feedList(ctx, tx, u.ID, false)
	if err != nil {
		return out, err
	}
	if u.GroupOptin {
		out.GroupFeeds, err = feedList(ctx, tx, u.ID, true)
		if err != nil {
			return out, err
		}
	}
	out.Groups, err = groupList(ctx, tx, u)
	if err != nil {
		return out, err
	}
	// The export includes only personally marked stories and subscribed sources.
	rows, err := tx.QueryContext(ctx, `SELECT e.id,e.feed_id,coalesce(nullif(e.original_key,''),e.key),e.title,e.url,coalesce(c.body,e.body),coalesce(c.body_html,e.body_html),e.image_url,e.published,st.read,st.saved,st.skipped,`+storySource+`,c.entry_id IS NOT NULL,coalesce(c.partial,0),coalesce(c.declared_words,0),e.site<>'',e.page_date FROM states st JOIN entries e ON e.id=st.entry_id JOIN feeds f ON f.id=e.feed_id LEFT JOIN article_copies c ON c.entry_id=e.id AND c.user_id=st.user_id WHERE st.user_id=? ORDER BY e.id`, u.ID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	pages := map[string]int{}
	for rows.Next() {
		var e Entry
		if err = rows.Scan(&e.ID, &e.FeedID, &e.Key, &e.Title, &e.URL, &e.Body, &e.BodyHTML, &e.ImageURL, &e.Published, &e.Read, &e.Saved, &e.Skipped, &e.Source, &e.FullStory, &e.PartialStory, &e.DeclaredWords, &e.SavedPage, &e.PageDate); err != nil {
			return out, err
		}
		if e.SavedPage {
			// A member can hold their own copy of a page and one sent to them.
			// In their export it is one story.
			if i, seen := pages[e.Key]; seen {
				kept := &out.Stories[i]
				kept.Read, kept.Saved = kept.Read || e.Read, kept.Saved || e.Saved
				kept.Skipped = kept.Skipped && !kept.Saved
				kept.PageDate = cmp.Or(kept.PageDate, e.PageDate)
				if !kept.FullStory && (e.FullStory || kept.Body == "") {
					kept.Body, kept.BodyHTML, kept.FullStory, kept.PartialStory, kept.DeclaredWords = e.Body, e.BodyHTML, e.FullStory, e.PartialStory, e.DeclaredWords
				}
				continue
			}
			pages[e.Key] = len(out.Stories)
		}
		out.Stories = append(out.Stories, e)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	sourceRows, err := tx.QueryContext(ctx, `SELECT DISTINCT f.id,f.url,f.title FROM feeds f WHERE EXISTS(SELECT 1 FROM entries e JOIN states st ON st.entry_id=e.id WHERE e.feed_id=f.id AND st.user_id=?) OR EXISTS(SELECT 1 FROM feed_group_members gm JOIN feed_groups g ON g.id=gm.group_id WHERE gm.feed_id=f.id AND g.user_id=?) OR EXISTS(SELECT 1 FROM entries e JOIN highlights h ON h.entry_id=e.id WHERE e.feed_id=f.id AND h.user_id=?) OR EXISTS(SELECT 1 FROM entries e JOIN listening_positions lp ON lp.entry_id=e.id WHERE e.feed_id=f.id AND lp.user_id=?) ORDER BY f.id`, u.ID, u.ID, u.ID, u.ID)
	if err != nil {
		return out, err
	}
	defer sourceRows.Close()
	for sourceRows.Next() {
		var f Feed
		if err = sourceRows.Scan(&f.ID, &f.URL, &f.Title); err != nil {
			return out, err
		}
		out.StorySources = append(out.StorySources, f)
	}
	if err = sourceRows.Err(); err != nil {
		return out, err
	}
	sourceRows.Close()
	if out.SharedWithYou, out.YouShared, err = exportShares(ctx, tx, u.ID); err != nil {
		return out, err
	}
	if out.ShareLinks, err = exportShareLinks(ctx, tx, u.ID); err != nil {
		return Export{}, err
	}
	if out.Listening, out.ListeningSpeed, err = exportListening(ctx, tx, u.ID); err != nil {
		return Export{}, err
	}
	if out.Highlights, err = exportHighlights(ctx, tx, u.ID); err != nil {
		return out, err
	}
	return out, tx.Commit()
}

func (s *Store) String() string { return fmt.Sprintf("reader store %p", s.DB) }
