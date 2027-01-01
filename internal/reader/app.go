package reader

import (
	"bytes"
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/airencracken/comfylib/admin"
	"github.com/airencracken/comfylib/analytics"
	"github.com/airencracken/comfylib/apiscope"
	"github.com/airencracken/comfylib/autobackup"
	"github.com/airencracken/comfylib/clientip"
	"github.com/airencracken/comfylib/connect"
	"github.com/airencracken/comfylib/csp"
	"github.com/airencracken/comfylib/displaytime"
	"github.com/airencracken/comfylib/invitation"
	"github.com/airencracken/comfylib/join"
	"github.com/airencracken/comfylib/problem"
	"github.com/airencracken/comfylib/ratelimit"
	"github.com/airencracken/comfylib/sharelink"
	"github.com/airencracken/comfylib/suite"
	"github.com/airencracken/comfylib/token"
	"github.com/airencracken/comfylib/twofactor"
	"github.com/airencracken/comfylib/ui"
	"github.com/airencracken/tidings/internal/topics"
)

//go:embed templates/*.html static/* catalog.json catalog_profiles.json small_web.json
var assets embed.FS

type Config struct {
	Version        string
	TrustedProxies clientip.Resolver
	Backups        *autobackup.Runner
	SecureCookies  bool
	BaseURL        string
	// PlainHTTP is TIDINGS_HOME_HTTP: whether the home network may use
	// Tidings without HTTPS.
	PlainHTTP      connect.PlainHTTP
	SearXNGURL     string
	SearXNGEngines string
	BraveAPIKey    string
	KagiAPIKey     string
	Demo           bool
}
type App struct {
	factor          *twofactor.HTTP
	activityHandler http.Handler
	monitor         *analytics.Monitor
	Store           *Store
	Fetcher         *Fetcher
	images          *imageCache
	articleSlots    chan struct{}
	articleSites    *articleBackoff
	previewSlots    chan struct{}
	smallWeb        func() (*smallWeb, error)
	webCache        webCache
	// linksRead is the last story read for links to other sites.
	linksRead           int64
	interestSearch      atomic.Pointer[interestSearch]
	searchLoading       sync.Mutex
	searchTries         chan struct{}
	trySearch           func(context.Context, searchService) (int, error)
	config              Config
	templates           *displaytime.Templates
	mux                 *http.ServeMux
	api                 *apiscope.Router
	tokenPaths          *http.ServeMux
	limit               limiter
	links               *sharelink.Links
	requests            *join.Requests
	joinPages           *join.Pages
	connect             *connect.Provider
	joinSkew            atomic.Int64
	shareLimit          *ratelimit.Limiter
	shareImageLimit     *ratelimit.Limiter
	refreshMu           sync.Mutex
	refreshRunning      bool
	refreshPending      map[int64]bool
	refreshAll          bool
	refreshForce        bool
	refreshCurrent      int64
	refreshCurrentAll   bool
	refreshCurrentForce bool
	refreshNextCheck    time.Time
	profileCache        profileCache
	placed              placedSources
	nameCache           nameCache
	senses              *senseCache
	// muteWork is held while StartMuteWork's job runs, and abbreviationsRead is
	// the last story it read for abbreviations.
	muteWork          sync.Mutex
	abbreviationsRead int64
	frontRunning      sync.Mutex
	// frontPosted is when the open days' Hacker News stories were posted, by
	// key. It is only used to see what is climbing, so a restart may lose it.
	frontPosted atomic.Pointer[map[string]time.Time]
	ctx         context.Context
	wg          sync.WaitGroup
	Catalog     []Suggestion
}
type requestContext struct {
	User          User
	Session, CSRF string
}
type contextKey struct{}
type page struct {
	Reading        *readingDashboard
	ReadingHistory bool
	ProfileStatus  profileStatus
	WebStatus      webStatus
	Finder         finderView
	Blogroll       blogrollView
	EndedTrials    []Feed
	EndingTrials   []Feed
	SourceSite     string
	SavePage       savePageView
	Radar          radarView
	Names          namesView
	StoryNames     []newsName
	FrontPages     frontPagesView
	Look           lookView
	FrontPagesOn   bool
	FrontStatus    frontStatus
	Recurring      recurringView
	Wander         wanderView
	// From is the discovery page a member is on, so following a source
	// brings them back to it.
	From             string
	FollowingNew     int64
	StoryFollowing   int64
	Following        []followedStory
	FollowedNames    []followedName
	Followed         followedStory
	FollowedArticles []followedArticle

	SharedStories   []sharedStory
	StoryShares     []sharedStory
	ShareRecipients []User
	SharedNew       bool
	ShareAccept     bool
	// ShareLink is the story page's "Share by link" panel; ShareLinks is a
	// list of links with, for the owner, the outside-sharing switch.
	ShareLink  *shareLinkView
	ShareLinks *shareLinkView

	Highlights       []highlight
	HighlightStories []highlightStory
	// SavedResults is a page of the member's saved search on the Saved page.
	SavedResults []savedSearchResult
	// EditionPage is the morning edition; EditionSettings and EditionGroups
	// fill its settings form and the reading table's link to it.
	// Mutes is the muted words page. MutedCount and MutedLink tell a shelf
	// how many stories muted words hid and where to see them.
	Mutes           *mutesPage
	MutedCount      int
	MutedLink       string
	EditionPage     *editionPage
	EditionSettings editionSettings
	EditionGroups   []FeedGroup
	ArticleHTML     template.HTML
	// Podcast listening: the Listening shelf, and on a story page the
	// member's saved position and playback speed in percent.
	Listening         []listeningEpisode
	ListeningPosition int64
	ListeningSpeed    int

	// JoinContent is a request-to-join page from comfylib join; JoinPanel
	// is the owner's requests panel under Admin; JoinBadge counts waiting
	// requests beside the Admin link; AskToJoin links the sign-in page to
	// the request form.
	JoinContent template.HTML
	JoinPanel   *joinPanel
	JoinBadge   template.HTML
	AskToJoin   bool

	FactorEnabled                                      bool
	FactorContent                                      template.HTML
	TimezoneControl                                    displaytime.Preference
	TimezoneInput                                      *string
	TimezoneError, TimezoneNotice                      string
	Overview                                           admin.View
	Fetching                                           fetchDashboard
	SourceChecks                                       []sourceCheck
	PaletteAttrs                                       template.HTMLAttr
	SitePalette                                        ui.Palette
	Title, Kind, Error, Notice, CSRF, ReturnTo, Invite string
	User                                               User
	Feeds, GroupFeeds                                  []Feed
	Entries                                            []Entry
	Story                                              Entry
	ReadingBack                                        string
	ReadingToken                                       string
	ReadingTokenActive                                 bool
	ReadingTokenScopes                                 []apiscope.Scope
	ReadingTokenOlder                                  bool
	MuteSource                                         Feed
	MutePhrases                                        string
	KeepPhrases                                        string
	RulePreview                                        []sourceRulePreview
	SourceDetail                                       sourceDetail
	PreviousStory, NextStory                           string
	ReadingReturns                                     map[int64]string
	ResumeStory                                        int64
	Filter                                             Filter
	More                                               bool
	Previous, Next                                     string
	Tags                                               []string
	CatalogSections                                    []catalogSection
	Starters                                           []starterView
	CatalogLanguages                                   []string
	CatalogCountries                                   []string
	CatalogPreview                                     catalogSource
	CatalogBack                                        string
	CatalogTotal                                       int
	GroupScope                                         bool
	Date                                               string
	Groups                                             []FeedGroup
	Collection                                         FeedGroup
	Refresh                                            RefreshStatus
	Fetch                                              fetchOverview
	ShowFetch                                          bool
	ImagesEnabled                                      bool
	Backup                                             autobackup.Status
	InviteRef                                          string
	Members                                            []Member
	Invitations                                        []Invitation
	InviteBrowse                                       invitation.Browse
	OlderInvites                                       string
	Discovered                                         []DiscoveredFeed
	AutoFetchNow, AutoFetchPaused                      bool
	DiscoveredTags                                     string
	CatalogFilter                                      catalogFilter
	CatalogCategories                                  []CatalogCategory
	SuggestionsEnabled                                 bool
	ShowCatalog                                        bool
	InterestSearchEnabled                              bool
	InterestQuery                                      string
	InterestTags                                       []string
	SavedInterests, LearnedTopics                      []string
	MutedTopics                                        []mutedTopic
	HiddenStories                                      *hiddenStories
	InterestProviders                                  []*interestProvider
	SearchSetup                                        []searchServiceView
	InterestProviderID                                 string
	InterestResults                                    []interestResult
	InterestCanFollow                                  bool
	Demo                                               bool
}

func NewApp(ctx context.Context, s *Store, c Config) (*App, error) {
	suiteFuncs, suiteErr := suite.TemplateFuncs("TIDINGS_")
	if suiteErr != nil {
		return nil, suiteErr
	}
	a := &App{Store: s, Fetcher: NewFetcher(), images: newImageCache(s.Directory), articleSlots: make(chan struct{}, 4), articleSites: newArticleBackoff(), previewSlots: make(chan struct{}, 3), searchTries: make(chan struct{}, 1), trySearch: searchOnce, config: c, senses: newSenseCache(), smallWeb: loadSmallWeb, ctx: ctx, mux: http.NewServeMux()}
	if err := a.loadSearch(ctx, ""); err != nil {
		return nil, err
	}
	funcs := template.FuncMap{"calendarSize": calendarSize, "partialStoryNote": partialStoryNote, "excerptOnly": excerptOnly, "sourceFetchBadge": sourceFetchBadge, "sourceFetchHint": sourceFetchHint, "autoReadSeconds": func() int { return storyAutoReadSeconds }, "storyCoverage": storyCoverage, "versionsBeyond": versionsBeyond, "storyStackShown": func() int { return storyStackShown }, "readingSection": readingSectionView, "readingRow": readingRowView, "backLabel": backLabel, "episodeClock": clock, "speeds": func() []int { return listeningSpeeds }, "speedLabel": speedLabel, "speedValue": func(percent int) string { return strings.TrimSuffix(speedLabel(percent), "x") }, "timezonePreference": displaytime.RenderPreference, "adminSummary": admin.Render, "backupNotice": admin.BackupNotice, "backupDetails": admin.BackupDetails,
		"themePicker": func() template.HTML { return ui.ThemePicker(true) },
		"palettes":    ui.Palettes,
		"uploadLimit": func(name string) string {
			return map[string]string{"opml": ui.Size(MaxOPMLBytes), "restore": ui.Size(MaxRestoreBytes)}[name]
		},
		"article":         renderArticle,
		"storyLocation":   storyLocation,
		"lower":           strings.ToLower,
		"trailOf":         a.trailOf,
		"cleanLink":       CleanArticleURL,
		"catalogLocation": catalogLocation,
		"catalogCategory": func(f catalogFilter, category string, group bool) string {
			f.Category, f.Page = category, 0
			return catalogLocation(f, group, "")
		},
		"catalogPage": func(f catalogFilter, delta int, group bool) string {
			f.Page += delta
			return catalogLocation(f, group, "")
		},
		"catalogPageNumber": func(f catalogFilter) int { return f.Page + 1 },
		"catalogCard": func(p page, source catalogSource) catalogCardView {
			return catalogCardView{catalogSource: source, CSRF: p.CSRF, GroupScope: p.GroupScope, Filter: p.CatalogFilter}
		},
		"byteSize":   func(n int) string { return ui.Size(int64(n)) },
		"roughWait":  roughDuration,
		"plural":     plural,
		"frontNames": frontNames, "frontHosts": frontHosts, "frontNew": frontNew, "frontAdded": frontAdded, "frontStoryRow": func(csrf string, story pickedStory, open bool) any {
			return struct {
				CSRF  string
				Story pickedStory
				Open  bool
			}{csrf, story, open}
		},
		"lookChoiceForm": func(csrf, kind string, story lookStory) any {
			return struct {
				CSRF, Kind string
				Story      lookStory
			}{csrf, kind, story}
		},
		"profileDate": func(day string) string {
			t, err := time.Parse("2006-01-02", day)
			if err != nil {
				return day
			}
			return t.Format("January 2, 2006")
		},
		"checked": func(n int64) string {
			if n == 0 {
				return "Not fetched yet"
			}
			return displaytime.New("UTC").Stamp(n)
		},
		"excerpt":      cardExcerpt,
		"heroInBody":   storyHeroInBody,
		"nameForm":     newNameForm,
		"separateForm": newSeparateForm,
		"nameColumn":   newNamesColumn,
		"barLeft":      barLeft,
		"barTop":       barTop,
		"topicNames":   func() []string { return slices.Sorted(slices.Values(topics.Names)) },
		"hasTopic":     slices.Contains[[]string],
		"lastWho":      lastWho,
		"host": func(s string) string {
			u, _ := url.Parse(s)
			if u == nil {
				return s
			}
			return u.Hostname()
		},

		"joinTags": func(tags []string) string { return strings.Join(tags, ", ") },
		"containsID": func(ids []int64, id int64) bool {
			for _, n := range ids {
				if n == id {
					return true
				}
			}
			return false
		},
	}
	for k, v := range displaytime.New("UTC").Funcs() {
		funcs[k] = v
	}
	parsed, err := template.New("pages").Funcs(suiteFuncs).Funcs(funcs).ParseFS(assets, "templates/*.html")
	if err != nil {
		return nil, err
	}
	a.templates, err = displaytime.NewTemplates(parsed, func(f displaytime.Formatter) template.FuncMap {
		m := f.Funcs()
		m["checked"] = func(n int64) string {
			if n == 0 {
				return "Not fetched yet"
			}
			return f.Stamp(n)
		}
		return m
	})
	if err != nil {
		return nil, err
	}

	if a.Catalog, err = loadCatalog(); err != nil {
		return nil, err
	}
	if a.links, err = a.newShareLinks(); err != nil {
		return nil, err
	}
	a.shareLimit = newShareLimit()
	a.shareImageLimit = newShareImageLimit()
	if err = a.newJoin(); err != nil {
		return nil, err
	}
	if a.connect, err = a.newConnect(); err != nil {
		return nil, err
	}
	a.routes()
	a.api = a.apiRoutes()
	// Site health: requests, status classes and latency per route pattern.
	a.monitor = analytics.NewMonitor(a.Store.DB)
	a.activityHandler = analytics.Maintenance(a.Store.DB, a.monitor.Middleware(a.mux))
	if err = a.registerTwoFactor(a.mux); err != nil {
		return nil, err
	}
	if err = a.registerSharedSignIn(a.mux); err != nil {
		return nil, err
	}
	return a, nil
}

func current(r *http.Request) requestContext {
	v, _ := r.Context().Value(contextKey{}).(requestContext)
	return v
}
func (a *App) cookieName() string {
	if a.config.SecureCookies {
		return "__Host-tidings"
	}
	return "tidings"
}
func (a *App) cookie(w http.ResponseWriter, name, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: age, HttpOnly: true, Secure: a.config.SecureCookies, SameSite: http.SameSiteLaxMode})
}

// basePolicy is the Content-Security-Policy for every response. Story pages
// with a podcast episode extend it with media-src; see storyPolicy.
const basePolicy = "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'; manifest-src 'self'"

// baseCSP is basePolicy parsed, for pages that widen one directive.
var baseCSP = csp.MustParse(basePolicy)

func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", basePolicy)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Forms need their origin: no-referrer hides it, and over plain HTTP the
	// cross-origin check then has nothing to go by. Other sites still learn nothing.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	if a.config.SecureCookies {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	}
	if r.URL.Path == "/healthz" {
		if r.Method != "GET" && r.Method != "HEAD" {
			http.Error(w, "Method not allowed", 405)
			return
		}
		if err := a.Store.DB.PingContext(r.Context()); err != nil {
			http.Error(w, "Unavailable", 503)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintln(w, "ok")
		return
	}
	if strings.HasPrefix(r.URL.Path, "/static/") || r.URL.Path == "/favicon.ico" {
		a.mux.ServeHTTP(w, r)
		return
	}
	// Share links are public: no session is read and no cookie set.
	if strings.HasPrefix(r.URL.Path, sharePath) {
		a.serveShareLink(w, r)
		return
	}
	// The request form and waiting page carry their own CSRF tokens and
	// never read the session: a pending account has none.
	if isJoinPath(r.URL.Path) {
		http.NewCrossOriginProtection().Handler(a.activityHandler).ServeHTTP(w, r)
		return
	}
	// Connections read the session themselves; Overlook's server has none.
	if a.connect.Handles(r) {
		a.serveConnect(w, r)
		return
	}
	// Token-authenticated API routes never see the session cookie.
	if a.isTokenRoute(r) {
		a.serveTokenAPI(w, r)
		return
	}
	var rc requestContext
	if c, err := r.Cookie(a.cookieName()); err == nil {
		rc.User, err = a.Store.Session(r.Context(), c.Value)
		if err != nil && err != sql.ErrNoRows {
			a.fail(w, r, err)
			return
		}
		if err == nil {
			rc.User.Timezone, err = a.Store.Timezone(r.Context(), rc.User.ID)
			if err != nil {
				a.fail(w, r, err)
				return
			}
			rc.Session = c.Value
		}
	}
	public := r.URL.Path == "/login" || a.factor.Enabled() && r.URL.Path == twofactor.LoginPath || r.URL.Path == "/join" || r.URL.Path == "/auth/shared/start" || r.URL.Path == "/auth/shared/callback"
	if rc.User.ID == 0 && !public {
		// A pending account sees the waiting page wherever it goes.
		if a.joinPages.RedirectPending(w, r) {
			return
		}
		if r.URL.Path == savePath && r.Method == http.MethodGet {
			a.keepForSignIn(w, r)
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if rc.Session == "" {
		name := a.cookieName() + "-form"
		c, err := r.Cookie(name)
		if err == nil && len(c.Value) == 64 {
			rc.Session = c.Value
		} else {
			rc.Session, _ = token.New()
			a.cookie(w, name, rc.Session, 3600)
		}
	}
	rc.CSRF = formToken(rc.Session)
	if r.Method != "GET" && r.Method != "HEAD" {
		formLimit := int64(2 << 20)
		if r.URL.Path == "/account/restore" {
			formLimit = MaxRestoreBytes + (64 << 10)
		} else if r.URL.Path == "/account/reading-pack" {
			formLimit = 4096
		}
		r.Body = http.MaxBytesReader(w, r.Body, formLimit)
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			if err := r.ParseMultipartForm(formLimit); err != nil {
				a.problem(w, withRequest(r, rc), http.StatusBadRequest, "", err)
				return
			}
			if r.MultipartForm != nil {
				defer r.MultipartForm.RemoveAll()
			}
		} else if err := r.ParseForm(); err != nil {
			a.problem(w, withRequest(r, rc), http.StatusBadRequest, "", err)
			return
		}
		if !token.Equal(r.PostFormValue("csrf"), rc.CSRF) {
			a.problems().Expired(w, withRequest(r, rc))
			return
		}
	}
	r = r.WithContext(context.WithValue(r.Context(), contextKey{}, rc))
	http.NewCrossOriginProtection().Handler(a.activityHandler).ServeHTTP(w, r)
}

// formToken is the CSRF token every form carries for a session.
func formToken(session string) string { return token.SessionCSRF(session, "tidings:forms") }

// withRequest attaches the request context before an early error page, so
// the header matches the signed-in state.
func withRequest(r *http.Request, rc requestContext) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), contextKey{}, rc))
}

func (a *App) routes() {
	a.mux.HandleFunc("POST /account/keyboard", a.saveKeyboard)
	a.mux.HandleFunc("POST /account/auto-fetch", a.saveAutoFetch)
	a.mux.HandleFunc("POST /account/auto-read", a.saveAutoRead)
	a.mux.HandleFunc("POST /account/layout", a.saveLayout)
	a.mux.HandleFunc("POST /story/{id}/fetch", a.fetchArticle)
	a.mux.HandleFunc("POST /story/{id}/read", a.readArticle)
	a.mux.HandleFunc("GET /story/{id}/image/{key}", a.storyImage)
	a.mux.HandleFunc("GET /api/v1/fetch-status", a.fetchStatus)
	a.mux.HandleFunc("GET /story/{id}/image", a.storyImage)
	a.mux.HandleFunc("POST /account/images", a.saveImages)
	a.mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/x-icon")
		http.ServeFileFS(w, r, assets, "static/favicon.ico")
	})
	shared := ui.Static(ui.Assets())
	a.mux.Handle("GET /static/comfy/", http.StripPrefix("/static/comfy/", shared))
	a.mux.Handle("GET /static/comfyware/", http.StripPrefix("/static/comfyware/", shared))
	static, _ := fs.Sub(assets, "static")
	a.mux.Handle("GET /static/", http.StripPrefix("/static/", ui.Static(static)))
	a.mux.HandleFunc("GET /{$}", a.home)
	a.mux.HandleFunc("GET /story/{id}", a.story)
	a.mux.HandleFunc("GET "+savePath, a.savePageForm)
	a.mux.HandleFunc("POST "+savePath, a.savePage)
	a.mux.HandleFunc("POST /story/{id}/follow", a.follow)
	a.mux.HandleFunc("GET /following", a.followingIndex)
	a.mux.HandleFunc("GET /following/{id}", a.followingDetail)
	a.mux.HandleFunc("POST /following/{id}/{action}", a.changeFollowing)
	a.mux.HandleFunc("POST /story/{id}/state", a.state)
	a.mux.HandleFunc("POST /story/{id}/send", a.sendStory)
	a.mux.HandleFunc("POST /story/{id}/share-link", a.createShareLink)
	a.mux.HandleFunc("GET /shared/links", a.shareLinksPage)
	a.mux.HandleFunc("POST /share-links/{id}/revoke", a.revokeShareLink)
	a.mux.HandleFunc("POST /shared/links/revoke-all", a.revokeAllShareLinks)
	a.mux.HandleFunc("POST /admin/share-links", a.saveOutsideSharing)
	a.mux.HandleFunc("POST /admin/share-links/joining", a.saveLinkPlaces)
	a.mux.HandleFunc("POST /admin/reading", a.saveReadingDashboard)
	a.mux.HandleFunc("POST /admin/discovery", a.saveCatalogRefresh)
	a.mux.HandleFunc("POST /admin/front-pages", a.saveFrontPages)
	a.mux.HandleFunc("POST /wander/send", a.sendFromWander)
	a.mux.HandleFunc("POST /admin/wander", a.saveWanderRefresh)
	a.mux.HandleFunc("GET /front-pages", a.frontPagesPage)
	a.mux.HandleFunc("GET "+lookPath, a.lookPage)
	a.mux.HandleFunc("GET "+lookChoicesPath, a.lookChoicesPage)
	a.mux.HandleFunc("POST "+lookChoicesPath, a.chooseLook)
	a.mux.HandleFunc("POST "+lookChoicesPath+"/{id}/undo", a.undoLook)
	a.mux.HandleFunc("POST /interests/about", a.setInterestMeaning)
	a.mux.HandleFunc("GET /discover/recurring", a.recurringPage)
	a.mux.HandleFunc("POST /discover/recurring/hide", a.changeSite(true))
	a.mux.HandleFunc("POST /discover/recurring/show", a.changeSite(false))
	a.mux.HandleFunc("GET /reading", a.readingPage)
	a.mux.HandleFunc("POST /reading/clear", a.clearReading)
	// The public route; ServeHTTP sends /share/ here without a session.
	a.mux.Handle(sharePath+"{token...}", a.publicShareHandler())
	a.mux.HandleFunc("GET "+sharePath+"{token}/image", a.shareImage)
	a.mux.HandleFunc("GET "+sharePath+"{token}/image/{key}", a.shareImage)
	a.mux.HandleFunc("GET /shared", a.sharedShelf)
	a.mux.HandleFunc("GET /shared/sent", a.sentShelf)
	a.mux.HandleFunc("POST /shared/{id}/{action}", a.changeShare)
	a.mux.HandleFunc("POST /account/sharing", a.saveSharePreference)
	a.mux.HandleFunc("POST /story/{id}/highlights", a.addHighlight)
	a.mux.HandleFunc("GET /highlights", a.highlightsPage)
	a.mux.HandleFunc("GET /edition", a.edition)
	a.mux.HandleFunc("GET /mutes", a.mutesPage)
	a.mux.HandleFunc("POST /mutes", a.addMute)
	a.mux.HandleFunc("POST /mutes/{id}/remove", a.removeMute)
	a.mux.HandleFunc("POST /account/edition", a.saveEdition)
	a.mux.HandleFunc("POST /highlights/{id}/{action}", a.changeHighlight)
	a.mux.HandleFunc("POST /story/{id}/listening", a.saveListeningPosition)
	a.mux.HandleFunc("GET /listening", a.listeningPage)
	a.mux.HandleFunc("POST /account/listening", a.saveListeningSpeed)
	a.mux.HandleFunc("POST /read-page", a.readPage)
	a.mux.HandleFunc("POST /refresh", a.refresh)
	a.mux.HandleFunc("POST /account/refresh", a.forceRefresh)
	a.mux.HandleFunc("POST /account/suggestions", a.saveSuggestions)
	a.mux.HandleFunc("GET /discover", a.findSources)
	a.mux.HandleFunc("GET "+wanderPath, a.wander)
	a.mux.HandleFunc("GET "+wanderPath+"/{site}", a.trail)
	a.mux.HandleFunc("POST "+wanderPath+"/hide", a.changeWanderSite(true))
	a.mux.HandleFunc("POST "+wanderPath+"/show", a.changeWanderSite(false))
	a.mux.HandleFunc("GET /radar", a.radar)
	a.mux.HandleFunc("GET /news", a.newsNames)
	a.mux.HandleFunc("GET /names", movedToNews)
	a.mux.HandleFunc("POST /names/follow", a.followNewsName)
	a.mux.HandleFunc("GET /following/names/{id}", a.followedNamePage)
	a.mux.HandleFunc("POST /following/names/{id}/remove", a.unfollowName)
	a.mux.HandleFunc("GET /names/review", a.reviewNames)
	a.mux.HandleFunc("GET /names/fixes.jsonl", a.downloadNameFixes)
	a.mux.HandleFunc("POST /names/fix", a.fixName)
	a.mux.HandleFunc("POST /names/fixes/{id}/remove", a.removeNameFix)
	a.mux.HandleFunc("POST /story/{id}/topics", a.fixTopics)
	a.mux.HandleFunc("POST /stories/separate", a.separateStory)
	a.mux.HandleFunc("GET /stories/separated.jsonl", a.downloadStorySplits)
	a.mux.HandleFunc("POST /stories/separated/{id}/remove", a.removeStorySplit)
	a.mux.HandleFunc("GET /topics/fixes.jsonl", a.downloadTopicFixes)
	a.mux.HandleFunc("POST /topics/fixes/{id}/remove", a.removeTopicFix)
	a.mux.HandleFunc("POST /discover/compare", a.compareSources)
	a.mux.HandleFunc("POST /discover/follow", a.followFindings)
	a.mux.HandleFunc("POST /discover/blogroll", a.sitesTheyRead)
	a.mux.HandleFunc("GET /sources", a.sources)
	a.mux.HandleFunc("GET /source/{id}", a.showSource)
	a.mux.HandleFunc("POST /source/{id}/follow", a.followKnownSource)
	a.mux.HandleFunc("POST /sources", a.subscribe)
	a.mux.HandleFunc("POST /sources/discover", a.discover)
	a.mux.HandleFunc("POST /sources/search", a.searchInterest)
	a.mux.HandleFunc("POST /sources/search/save", a.changeSavedInterest(false))
	a.mux.HandleFunc("POST /sources/search/remove", a.changeSavedInterest(true))
	a.mux.HandleFunc("POST /interests/mute", a.changeMutedTopic(false))
	a.mux.HandleFunc("POST /interests/unmute", a.changeMutedTopic(true))
	a.mux.HandleFunc("POST /interests/mute/guess", a.setMuteGuess)
	a.mux.HandleFunc("GET "+hiddenPath, a.hiddenPage)
	a.mux.HandleFunc("POST "+hiddenPath+"/{id}/show", a.changeHidden(true))
	a.mux.HandleFunc("POST "+hiddenPath+"/{id}/hide", a.changeHidden(false))
	a.mux.HandleFunc("POST /admin/interest-provider/check", a.checkInterestProvider)
	a.mux.HandleFunc("POST /admin/search", a.saveSearchService)
	a.mux.HandleFunc("POST /admin/search/remove", a.forgetSearchService)
	a.mux.HandleFunc("POST /sources/search/follow", a.followInterest)
	a.mux.HandleFunc("POST /sources/collection", a.followStarter)
	a.mux.HandleFunc("POST /sources/preview", a.previewSource)
	a.mux.HandleFunc("POST /groups/{id}/rename", a.renameGroup)
	a.mux.HandleFunc("POST /account/members/{id}", a.memberAction)
	a.mux.HandleFunc("POST /account/invitations/revoke", a.revokeInvite)
	a.mux.HandleFunc("POST /sources/{id}/remove", a.unsubscribe)
	a.mux.HandleFunc("POST /sources/{id}/tags", a.sourceTags)
	a.mux.HandleFunc("POST /sources/{id}/move", a.moveSourceAddress)
	a.mux.HandleFunc("GET /sources/{id}/mutes", a.sourceMutePage)
	a.mux.HandleFunc("POST /sources/{id}/mutes", a.sourceMutePage)
	a.mux.HandleFunc("GET /groups", a.groups)
	a.mux.HandleFunc("POST /groups", a.createGroup)
	a.mux.HandleFunc("GET /groups/{id}", a.group)
	a.mux.HandleFunc("POST /groups/{id}", a.saveGroup)
	a.mux.HandleFunc("POST /groups/{id}/delete", a.deleteGroup)
	a.mux.HandleFunc("POST /sources/import", a.importOPML)
	a.mux.HandleFunc("GET /subscriptions.opml", a.exportOPML)
	a.mux.HandleFunc("GET /api/v1/export", a.export)
	a.mux.HandleFunc("GET /account/export", a.downloadReadingData)
	a.mux.HandleFunc("POST /account/reading-pack", a.downloadReadingPack)
	a.mux.HandleFunc("GET /account", a.account)
	a.mux.HandleFunc("GET /account/reading-token", a.readingTokenSettings)
	a.mux.HandleFunc("POST /account/reading-token", a.readingTokenSettings)
	a.mux.HandleFunc("POST /account/timezone", a.saveTimezone)
	a.mux.HandleFunc("GET /admin/metrics", a.metrics)
	a.mux.HandleFunc("GET /sources/fetching", a.fetching)
	a.mux.HandleFunc("GET /admin", a.admin)
	a.mux.HandleFunc("POST /admin/palette", a.savePalette)
	a.mux.HandleFunc("POST /admin/ask-to-join", a.saveAskToJoin)
	a.mux.HandleFunc("POST /admin/requests", a.decideRequest)
	a.mux.HandleFunc("POST /admin/requests/limits", a.saveJoinLimits)
	a.mux.Handle(joinPrefix, a.joinPages)
	a.mux.Handle(joinPrefix+"/", a.joinPages)
	a.mux.Handle(connect.Path, a.connect)
	a.mux.Handle(connect.Path+"/", a.connect)
	a.mux.HandleFunc("GET "+signedInPath, a.signedIn)
	a.mux.HandleFunc("GET /account/invitations", a.invitations)
	a.mux.HandleFunc("POST /account/restore", a.restorePersonal)
	a.mux.HandleFunc("POST /account/household", a.groupOptin)
	a.mux.HandleFunc("POST /account/password", a.password)
	a.mux.HandleFunc("POST /account/invite", a.invite)
	a.mux.HandleFunc("GET /login", a.login)
	a.mux.HandleFunc("POST /login", a.login)
	a.mux.HandleFunc("GET /join", a.join)
	a.mux.HandleFunc("POST /join", a.join)
	a.mux.HandleFunc("POST /logout", a.logout)
}

func (a *App) render(w http.ResponseWriter, r *http.Request, p page, status int) {
	if search := a.interestSearch.Load(); search != nil {
		p.InterestProviders = search.providers
	}
	if err := a.renderPage(w, r, a.withPageData(r, p), status); err != nil {
		a.problem(w, r, http.StatusInternalServerError, "", err)
	}
}

// withPageData fills the parts of a page every view shares.
func (a *App) withPageData(r *http.Request, p page) page {
	if p.From == "" {
		p.From = discoveryPage(r)
	}
	if p.From != "" && p.Notice == "" {
		p.Notice = notice(r)
	}
	p.FactorEnabled = a.factor.Enabled()
	p.Demo = a.config.Demo
	palette, err := a.Store.SitePalette(r.Context())
	if err != nil {
		slog.WarnContext(r.Context(), "read site palette", "error", err)
	}
	p.PaletteAttrs = ui.PaletteAttrs(palette)
	p.SitePalette = palette
	p.Refresh = a.RefreshStatus(current(r).User.ID)
	if current(r).User.ID > 0 && p.Kind != "metrics" {
		p.ImagesEnabled, _ = a.Store.ImagesEnabled(r.Context())
		var err error
		p.Fetch, err = a.fetchOverview(r.Context(), current(r).User.ID, preferredTimezone(r))
		if err != nil {
			p.Fetch = fetchOverview{State: "unavailable", Message: "Fetch status is unavailable."}
		}
		p.ShowFetch = showFetch(r, p.Kind, p.Fetch, p.Refresh)
	}
	if p.Kind == "home" || p.Kind == "look" {
		follows, err := a.Store.followings(r.Context(), current(r).User.ID, 0, time.Now())
		if err != nil {
			slog.WarnContext(r.Context(), "read followed story counts", "error", err)
		}
		for _, story := range follows {
			p.FollowingNew += story.NewCount
		}
		p.SharedNew, err = a.Store.hasNewShares(r.Context(), current(r).User.ID)
		if err != nil {
			slog.WarnContext(r.Context(), "read shared story shelf", "error", err)
		}
		if p.FrontPagesOn, err = a.Store.FrontPagesEnabled(r.Context()); err != nil {
			slog.WarnContext(r.Context(), "read front pages choice", "error", err)
		}
	}
	if p.Kind == "home" || p.Kind == "look" || p.Kind == "account" {
		u := current(r).User
		var err error
		p.EditionSettings, err = a.Store.editionSettings(r.Context(), u.ID)
		if err != nil {
			slog.WarnContext(r.Context(), "read morning edition settings", "error", err)
		}
		if p.Kind == "account" {
			groups, err := a.Store.Groups(r.Context(), u)
			if err != nil {
				slog.WarnContext(r.Context(), "read groups for morning edition", "error", err)
			}
			for _, g := range groups {
				if !g.Household || u.GroupOptin {
					p.EditionGroups = append(p.EditionGroups, g)
				}
			}
		}
	}
	if p.Kind == "login" {
		p.AskToJoin, _ = a.Store.AskToJoin(r.Context()) // a failed read shows the invitation text
	}
	if current(r).User.Owner {
		if count, err := a.requests.Count(r.Context()); err != nil {
			slog.WarnContext(r.Context(), "count requests to join", "error", err)
		} else {
			p.JoinBadge = join.Badge(count)
		}
		p.Backup = a.config.Backups.Status()
		if p.Kind == "admin" || p.Kind == "metrics" {
			p.Overview = admin.WithOperations(p.Overview, a.config.Version, p.Backup, "TIDINGS_")
		}
	}
	rc := current(r)
	p.User = rc.User
	p.Overview.Timezone = preferredTimezone(r)
	p.TimezoneControl = timezoneControl(r, p.TimezoneInput, p.TimezoneError, p.TimezoneNotice)
	p.CSRF = rc.CSRF
	p.Date = displaytime.New(preferredTimezone(r)).Format(time.Now(), "Monday, January 2")
	if p.Kind == "story" {
		p.ReadingBack = storyReturn(r.URL.Query())
		p.ReturnTo = storyLocation(p.Story.ID, "", p.ReadingBack)
		p.PreviousStory, p.NextStory = a.storyNeighbors(r, p.Story.ID, p.ReadingBack)
	}
	if p.ReturnTo == "" {
		p.ReturnTo = r.URL.RequestURI()
	}
	return p
}

// renderPage writes a complete page, or nothing when the template fails.
func (a *App) renderPage(w http.ResponseWriter, r *http.Request, p page, status int) error {
	var b bytes.Buffer
	if err := a.templates.ExecuteTemplate(&b, preferredTimezone(r), "layout", p); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
	return nil
}

// problem writes an error page inside the Tidings layout, or JSON for API
// requests. detail goes to the log only.
func (a *App) problem(w http.ResponseWriter, r *http.Request, status int, message string, detail error) {
	a.problems().Write(w, r, status, message, detail)
}

func (a *App) problems() problem.Writer {
	return problem.Writer{Layout: func(w http.ResponseWriter, r *http.Request, pg problem.Page) error {
		return a.renderPage(w, r, a.withPageData(r, page{Title: pg.Title, Kind: "error", Error: pg.Message, ReturnTo: "/"}), pg.Status)
	}}
}

// showFetch keeps fetch progress off reading pages. Sources always shows it;
// the reading table shows it only while this reader's own fetch is pending or
// running, or right after they asked for one. Scheduled background checks of
// every source do not interrupt reading.
func showFetch(r *http.Request, kind string, fetch fetchOverview, status RefreshStatus) bool {
	switch kind {
	case "sources":
		return true
	case "home":
		return status.Requested || fetch.State == "waiting" || r.URL.Query().Get("notice") == "refresh"
	}
	return false
}

func (a *App) fail(w http.ResponseWriter, r *http.Request, err error) {
	a.problem(w, r, http.StatusInternalServerError, "", err)
}
func (a *App) bad(w http.ResponseWriter, r *http.Request, msg string) {
	a.problem(w, r, http.StatusBadRequest, msg, nil)
}
func back(r *http.Request) string {
	s := r.PostFormValue("return_to")
	u, err := url.Parse(s)
	if err != nil || u.IsAbs() || u.Host != "" || !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.ContainsAny(s, "\\\r\n") {
		return "/"
	}
	if shelf := readingList(s); shelf != nil && shelf.Fragment == readingPosition {
		return shelf.String()
	}
	return u.RequestURI()
}

// discoveryPage is the page to come back to after following something: the one
// being shown, or the one a comparison or search was started from. It is ""
// for any other page.
func discoveryPage(r *http.Request) string {
	address := r.URL
	if r.Method == http.MethodPost {
		from := r.PostForm["from"]
		if len(from) != 1 || len(from[0]) > 2048 {
			return ""
		}
		var err error
		if address, err = url.Parse(from[0]); err != nil {
			return ""
		}
	}
	if address.IsAbs() || address.Host != "" || address.User != nil {
		return ""
	}
	site, below := strings.CutPrefix(address.Path, wanderPath+"/")
	if !slices.Contains([]string{"/discover", "/discover/recurring", "/radar", wanderPath}, address.Path) && (!below || site == "" || strings.Contains(site, "/")) {
		return ""
	}
	q, err := url.ParseQuery(address.RawQuery)
	if err != nil {
		return ""
	}
	q.Del("notice")
	return (&url.URL{Path: address.Path, RawQuery: q.Encode()}).String()
}

// afterFollowing is where following sources leads: back to the page they were
// found on, or to the member's sources.
func afterFollowing(r *http.Request, did string) string {
	from := discoveryPage(r)
	if from == "" {
		return "/sources?notice=" + did + "#your-sources"
	}
	if strings.Contains(from, "?") {
		return from + "&notice=" + did
	}
	return from + "?notice=" + did
}

// backToReading is where a choice made in the reading view returns, with a
// notice about it.
func backToReading(r *http.Request, did string) string {
	u, err := url.Parse(back(r))
	if err != nil || u.Path != "/" {
		u = &url.URL{Path: "/"}
	}
	q := u.Query()
	q.Set("notice", did)
	u.RawQuery = q.Encode()
	return u.String()
}
func notice(r *http.Request) string {
	return map[string]string{"layout": "Page width saved.", "keyboard": "Your reading preferences were saved.", "images": "Feed image settings saved.", "suggestions": "Suggested categories saved. Existing subscriptions were kept.", "restored": "Your reading data was merged. Existing choices were kept.", "subscribed": "Source added.", "feeds-followed": "Selected feeds followed.", "trial-started": "Trial started. These sources unfollow themselves in two weeks unless you keep them.", "kept": "You now follow this source for good.", "removed": "Source removed. Your saved stories are kept.", "imported": "Your subscriptions were imported.", "read": "These stories are marked as read.", "joined": "Your account is ready. You can sign in now.", "password": "Password changed. Please sign in again.", "palette": "Site colors saved.", "sharing": "Your sharing choice was saved.", "moved": "The source now uses its new address.", "edition": "Your morning edition settings were saved.", "muted": "Stories with that word or phrase are now hidden.", "unmuted": "That word or phrase is no longer muted.", "link-revoked": linkRevokedNotice, "outside-sharing": "Your sharing by link choice was saved.", "link-places": "Your choice about joining by share link was saved.", "ask-to-join": "Your choice about requests to join was saved.", "reading-dashboard": "Your choice about reading history was saved.", "discovery-profiles": "Your choice about directory profiles was saved.", "front-pages": "Your choice about front pages was saved.", "search-saved": "Web search works, and is ready to use.", "search-empty": "Web search answered, but found nothing for a test search. It is saved. If searches stay empty, check which search engines it uses.", "search-removed": "That search service is removed.", "wander-refresh": "Your choice about checking small sites was saved.", "look-undone": "That choice is undone.", "interest-meaning": "Your interest was saved.", "mute-guess": "Tidings is looking through your stories for this topic. It can take a minute.", "mute-named": "Only stories that name this topic are hidden now.", "hidden-shown": "That story is back, and it will stay.", "hidden-again": "That story is hidden again.", "wander-hidden": "Tidings will not show you that site again. You can bring it back at the bottom of this page.", "wander-shown": "Tidings can show you that site again.", "site-hidden": "Tidings will not suggest that site again.", "site-shown": "Tidings can suggest that site again.", "wander-sent": "Sent. It is on their From your people shelf now.", "wander-sent-link": "Sent as a link. It is on their From your people shelf now. Tidings could not read the page itself."}[r.URL.Query().Get("notice")]
}
func scope(r *http.Request) bool { return r.FormValue("scope") == "household" }

func parseFilter(r *http.Request) (Filter, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return Filter{}, errors.New("invalid reading filters")
	}
	f := Filter{View: q.Get("view"), Query: strings.TrimSpace(q.Get("q")), Tag: q.Get("tag")}
	if f.View == "" {
		f.View = "unread"
	}
	if f.View == "for-you" {
		f.View = interestView
	}
	switch f.View {
	case "unread", "all", "saved", "group", "skipped", interestView, storySearchView, sourceReviewView:
	default:
		return f, errors.New("unknown reading shelf")
	}
	if f.View == interestView && (q.Has("page") || q.Has("cursor") || q.Has("direction")) {
		return f, errors.New("Interest matches has one page of results")
	}
	switch q.Get("muted") {
	case "":
	case "1":
		if len(q["muted"]) > 1 || !mutesApply(f) {
			return f, errors.New("this shelf has no muted stories")
		}
		f.Muted = true
	default:
		return f, errors.New("invalid muted filter")
	}
	if len(f.Query) > 300 || len(f.Tag) > 160 {
		return f, errors.New("search or tag is too long")
	}
	if f.View == storySearchView {
		if err := validateStoryQuery(f.Query); err != nil {
			return f, err
		}
		f.SearchStatus = q.Get("status")
		if len(q["status"]) > 1 || !validStorySearchStatus(f.SearchStatus) {
			return f, errors.New("invalid reading status")
		}
	}
	if q.Get("page") != "" {
		n, e := strconv.Atoi(q.Get("page"))
		if e != nil || n < 0 || n > 10000 {
			return f, errors.New("invalid page")
		}
		f.Page = n
	}
	if q.Get("feed") != "" {
		n, e := strconv.ParseInt(q.Get("feed"), 10, 64)
		if e != nil || n < 1 {
			return f, errors.New("invalid source")
		}
		f.FeedID = n
	}
	if q.Get("group") != "" {
		n, e := strconv.ParseInt(q.Get("group"), 10, 64)
		if e != nil || n < 1 {
			return f, errors.New("invalid feed group")
		}
		f.GroupID = n
	}
	if raw := q.Get("cursor"); raw != "" {
		if len(q["cursor"]) != 1 || len(raw) > 45 {
			return f, errors.New("invalid cursor")
		}
		parts := strings.Split(raw, ":")
		if len(parts) != 2 {
			return f, errors.New("invalid cursor")
		}
		var e error
		f.CursorPublished, e = strconv.ParseInt(parts[0], 10, 64)
		if e != nil {
			return f, errors.New("invalid cursor")
		}
		f.CursorID, e = strconv.ParseInt(parts[1], 10, 64)
		if e != nil || f.CursorID <= 0 {
			return f, errors.New("invalid cursor")
		}
		if len(q["direction"]) != 1 {
			return f, errors.New("invalid cursor direction")
		}
		direction := q.Get("direction")
		if direction != "older" && direction != "newer" {
			return f, errors.New("invalid cursor direction")
		}
		f.Reverse = direction == "newer"
	} else if q.Get("direction") != "" {
		return f, errors.New("cursor required")
	}
	return f, nil
}

// topicRedirect maps a bookmarked Topic filter to the equivalent tag filter.
// Topics became each source's first tag in schema 7.
func topicRedirect(w http.ResponseWriter, r *http.Request) bool {
	q := r.URL.Query()
	if _, ok := q["topic"]; !ok {
		return false
	}
	topic := q.Get("topic")
	q.Del("topic")
	if len(topic) <= 160 {
		if tag, err := topicTag(topic); err == nil && tag != "" && q.Get("tag") == "" {
			q.Set("tag", tag)
		}
	}
	target := "/"
	if encoded := q.Encode(); encoded != "" {
		target += "?" + encoded
	}
	http.Redirect(w, r, target, http.StatusMovedPermanently)
	return true
}

func (a *App) home(w http.ResponseWriter, r *http.Request) {
	u := current(r).User
	if topicRedirect(w, r) {
		return
	}
	f, err := parseFilter(r)
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	if f.View == interestView {
		// Worth a look took the place of Interest matches.
		http.Redirect(w, r, lookPath, http.StatusSeeOther)
		return
	}
	if f.View == "group" && !u.GroupOptin {
		a.render(w, r, page{Title: "The household table", Kind: "group-off"}, 200)
		return
	}
	p := page{Title: "Your reading table", Kind: "home", Filter: f, Notice: notice(r)}
	if f.GroupID > 0 {
		g, e := a.Store.Group(r.Context(), u, f.GroupID)
		if e == sql.ErrNoRows {
			a.problem(w, r, http.StatusNotFound, "", nil)
			return
		}
		if e != nil {
			a.fail(w, r, e)
			return
		}
		if g.Household && !u.GroupOptin {
			a.render(w, r, page{Title: "The household table", Kind: "group-off"}, 200)
			return
		}
		p.Title = g.Name
		p.Collection = g
	}
	if f.View == "saved" {
		p.Title = "Saved for later"
	}
	if f.View == "skipped" {
		p.Title = "Skipped"
	}
	if f.View == sourceReviewView {
		p.Title = "Unclear stories"
	}
	if f.View == "all" {
		p.Title = "All stories"
	}
	if f.View == storySearchView {
		p.Title = "Search stories"
	}
	if f.View == "group" {
		p.Title = "The household table"
	}
	if f.View != storySearchView {
		p.EndingTrials, err = a.Store.endingTrials(r.Context(), u.ID, time.Now())
		if err != nil {
			a.fail(w, r, err)
			return
		}
	}
	p.Groups, err = a.Store.Groups(r.Context(), u)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if f.View == "saved" && f.Query != "" {
		a.savedSearchPage(w, r, p)
		return
	}
	p.Entries, p.More, err = a.Store.Entries(r.Context(), u.ID, f)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	p.MutedCount, err = a.Store.mutedCount(r.Context(), u.ID, f, p.Entries, p.More)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	p.MutedLink = mutedLink(f)
	if f.Muted {
		p.Title = "Muted stories"
	}
	p.Feeds, err = a.Store.Feeds(r.Context(), u.ID, false)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if u.GroupOptin {
		p.GroupFeeds, err = a.Store.Feeds(r.Context(), u.ID, true)
		if err != nil {
			a.fail(w, r, err)
			return
		}
	}
	seen := map[string]bool{}
	for _, list := range [][]Feed{p.Feeds, p.GroupFeeds} {
		for _, feed := range list {
			for _, tag := range feed.Tags {
				if !seen[tag] {
					p.Tags = append(p.Tags, tag)
					seen[tag] = true
				}
			}
		}
	}
	sort.Strings(p.Tags)
	query := r.URL.Query()
	p.ResumeStory = resumeStory(p.Entries, resumeCandidates(query))
	query.Del("resume")
	shelf := &url.URL{Path: "/", RawQuery: query.Encode()}
	p.ReturnTo = shelf.String()
	p.ReadingReturns = readingReturns(shelf, p.Entries)
	if len(p.Entries) > 0 {
		last := p.Entries[len(p.Entries)-1]
		query.Set("cursor", fmt.Sprintf("%d:%d", last.Published, last.ID))
		query.Set("direction", "older")
	}
	query.Set("page", strconv.Itoa(f.Page+1))
	p.Next = "/?" + query.Encode()
	if len(p.Entries) > 0 {
		first := p.Entries[0]
		query.Set("cursor", fmt.Sprintf("%d:%d", first.Published, first.ID))
		query.Set("direction", "newer")
	}
	query.Set("page", strconv.Itoa(f.Page-1))
	p.Previous = "/?" + query.Encode()
	a.render(w, r, p, 200)
}
func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		return 0, errors.New("invalid story or source")
	}
	return id, nil
}
func (a *App) story(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	e, err := a.Store.Entry(r.Context(), current(r).User.ID, id)
	if err == sql.ErrNoRows {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if r.Method == http.MethodGet && !strings.Contains(r.Header.Get("Sec-Purpose"), "prefetch") && r.Header.Get("Purpose") != "prefetch" {
		if err := a.Store.recordStoryVisit(r.Context(), current(r).User.ID, e.ID, time.Now()); err != nil && r.Context().Err() == nil {
			slog.Warn("could not record a story opening", "error", err)
		}
		if err := a.Store.markSharesOpened(r.Context(), current(r).User.ID, e.ID, time.Now()); err != nil && r.Context().Err() == nil {
			slog.Warn("could not record a shared story opening", "error", err)
		}
	}
	a.renderStory(w, r, e, http.StatusOK, nil)
}

// renderStory writes the story page. adjust, when set, changes the "Share by
// link" panel after a create, and opens it.
func (a *App) renderStory(w http.ResponseWriter, r *http.Request, e Entry, status int, adjust func(*sharelink.Form, *shareLinkView)) {
	id := e.ID
	labeled := []Entry{e}
	if err := a.Store.attachSourceFetchLabels(r.Context(), labeled); err != nil {
		a.fail(w, r, err)
		return
	}
	e = labeled[0]
	follow, err := storyFollowForEntry(r.Context(), a.Store.DB, current(r).User.ID, id)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if e.OtherVersions, err = a.Store.stackedStories(r.Context(), current(r).User.ID, id); err != nil {
		a.fail(w, r, err)
		return
	}
	p := page{Title: e.Title, Kind: "story", Story: e, StoryFollowing: follow}
	if p.StoryShares, err = a.Store.storyShares(r.Context(), current(r).User.ID, e.ID); err != nil {
		a.fail(w, r, err)
		return
	}
	if p.ShareRecipients, err = a.Store.shareRecipients(r.Context(), current(r).User.ID); err != nil {
		a.fail(w, r, err)
		return
	}
	highlights, err := a.Store.storyHighlights(r.Context(), current(r).User.ID, e.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	images, err := a.Store.ImagesEnabled(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	p.ArticleHTML, p.Highlights = markHighlights(string(renderArticle(e, images)), highlights)
	if p.ShareLink, err = a.shareLinkPanel(r.Context(), r, e, highlights, adjust); err != nil {
		a.fail(w, r, err)
		return
	}
	if p.StoryNames, err = a.storyNames(r, e); err != nil {
		a.fail(w, r, err)
		return
	}
	policy, playable := storyPolicy(e.AudioURL)
	if !playable {
		// An episode whose address cannot be named safely in the policy
		// gets no player and no link.
		e.AudioURL, p.Story.AudioURL = "", ""
	}
	if e.AudioURL != "" {
		if p.ListeningPosition, err = a.Store.listeningPosition(r.Context(), current(r).User.ID, e.ID); err != nil {
			a.fail(w, r, err)
			return
		}
		if p.ListeningSpeed, err = a.Store.listeningSpeed(r.Context(), current(r).User.ID); err != nil {
			a.fail(w, r, err)
			return
		}
		w.Header().Set("Content-Security-Policy", policy)
	}
	switch r.URL.Query().Get("notice") {
	case "sent":
		p.Notice = "Sent. It will wait on their From your people shelf."
	case "link-revoked":
		p.Notice = linkRevokedNotice
	default:
		if e.SavedPage || r.URL.Query().Get("notice") == "page-known" {
			p.Notice = pageNotices[r.URL.Query().Get("notice")]
		}
	}
	if !e.FullStory && (e.articleBlocked || r.URL.Query().Get("notice") == "article-blocked") {
		p.Notice = articleBlockedNotice
	} else if r.URL.Query().Get("notice") == "article-feed" && !e.FullStory {
		p.Notice = "The full story could not load. You can read the feed’s copy or try Get full story."
	}
	if status == http.StatusOK && adjust == nil && p.Notice == "" {
		wants, waiting := a.fetchesOnOpen(r, e), a.articleSites.waiting(e.URL, time.Now())
		p.AutoFetchNow, p.AutoFetchPaused = wants && !waiting, wants && waiting
	}
	a.render(w, r, p, status)
}
func (a *App) state(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	field := r.PostFormValue("field")
	value := r.PostFormValue("value")
	if !stateFields[field] || (value != "true" && value != "false") || len(r.PostForm["field"]) != 1 || len(r.PostForm["value"]) != 1 {
		a.bad(w, r, "Invalid reading state")
		return
	}
	err = a.Store.SetState(r.Context(), current(r).User.ID, id, field, value == "true")
	if err == sql.ErrNoRows {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, back(r), 303)
}
func (a *App) readPage(w http.ResponseWriter, r *http.Request) {
	withVersions := r.PostForm["versions"]
	if len(withVersions) != 0 && (len(withVersions) != 1 || withVersions[0] != "true") {
		a.bad(w, r, "Invalid story versions")
		return
	}
	var ids []int64
	for _, s := range r.PostForm["id"] {
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil || id < 1 {
			a.bad(w, r, "Invalid story")
			return
		}
		ids = append(ids, id)
	}
	if err := a.Store.markPage(r.Context(), current(r).User.ID, ids, len(withVersions) != 0); err != nil {
		if err == sql.ErrNoRows {
			a.problem(w, r, http.StatusNotFound, "", nil)
		} else {
			a.fail(w, r, err)
		}
		return
	}
	u, _ := url.Parse(back(r))
	q := u.Query()
	if u.Fragment != readingPosition {
		q.Del("page")
	}
	q.Set("notice", "read")
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), 303)
}

func (a *App) sources(w http.ResponseWriter, r *http.Request) {
	u := current(r).User
	p := page{Title: "Your sources", Kind: "sources", GroupScope: scope(r), Notice: notice(r)}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		a.bad(w, r, "Invalid source filters")
		return
	}
	p.CatalogFilter, err = readCatalogFilter(values)
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	if p.GroupScope {
		p.Title = "Household sources"
	}
	p.Feeds, err = a.Store.Feeds(r.Context(), u.ID, p.GroupScope)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if !p.GroupScope || u.Owner {
		enabled, err := a.Store.CatalogCategories(r.Context())
		if err != nil {
			a.fail(w, r, err)
			return
		}
		p.SuggestionsEnabled = len(enabled) > 0
		p.InterestSearchEnabled = a.interestSearch.Load() != nil
		p.ShowCatalog = !p.InterestSearchEnabled || p.CatalogFilter.Active() || values.Get("catalog") == "1"
		if p.InterestSearchEnabled {
			p.InterestTags = interestTags(p.Feeds)
		}
		if !p.GroupScope {
			p.EndedTrials, err = a.Store.endedTrials(r.Context(), u.ID)
			if err != nil {
				a.fail(w, r, err)
				return
			}
			p.SavedInterests, err = a.Store.savedInterests(r.Context(), u.ID)
			if err != nil {
				a.fail(w, r, err)
				return
			}
		}
		if !p.ShowCatalog {
			a.render(w, r, p, http.StatusOK)
			return
		}
		p.CatalogCategories = catalogCategories(a.Catalog, enabled)
		p.CatalogLanguages = catalogLanguages(a.Catalog, enabled)
		if p.CatalogFilter.LocalNews() && enabled[localNewsCategory] {
			p.CatalogCountries = localNewsCountries(a.Catalog)
		}
		p.CatalogSections = browseCatalog(a.Catalog, enabled, p.Feeds, p.CatalogFilter)
		for _, section := range p.CatalogSections {
			p.CatalogTotal += section.Count
		}
		if !p.CatalogFilter.Active() {
			p.Starters = starterViews(a.Catalog, enabled, p.Feeds)
		}
	}
	a.render(w, r, p, 200)
}
func (a *App) subscribe(w http.ResponseWriter, r *http.Request) {
	u := current(r).User
	group := scope(r)
	if group && !u.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	filter, err := readCatalogFilter(r.PostForm)
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	f := Feed{URL: r.PostFormValue("url")}
	f.Tags, err = ParseTags(r.PostFormValue("tags"))
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	if r.PostForm.Get("find") == "1" {
		if f.URL, err = a.findFeed(w, r, f.URL, r.PostFormValue("tags"), group); err != nil {
			a.bad(w, r, err.Error())
			return
		}
		if f.URL == "" {
			return // the member is choosing one
		}
	}
	if err := a.Store.Subscribe(r.Context(), u.ID, []Feed{f}, group); err != nil {
		a.bad(w, r, err.Error())
		return
	}
	a.StartRefresh(u.ID, false)
	values := url.Values{"notice": {"subscribed"}}
	if r.PostForm.Has("catalog_q") {
		http.Redirect(w, r, catalogLocation(filter, group, "subscribed"), http.StatusSeeOther)
		return
	}
	if group {
		values.Set("scope", "household")
	}
	target := url.URL{Path: "/sources", RawQuery: values.Encode()}
	http.Redirect(w, r, target.String(), 303)
}
func (a *App) unsubscribe(w http.ResponseWriter, r *http.Request) {
	u := current(r).User
	group := scope(r)
	if group && !u.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	id, err := pathID(r)
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	if err = a.Store.Unsubscribe(r.Context(), u.ID, id, group); err != nil {
		a.fail(w, r, err)
		return
	}
	to := "/sources?notice=removed"
	if group {
		to += "&scope=household"
	}
	if r.PostForm.Get("from") == "source" {
		if _, err := a.Store.sourceDetails(r.Context(), u.ID, id, false); err == nil {
			to = sourceLocation(id, false, "removed")
		}
	}
	if r.PostForm.Get("from") == "reading" && !group {
		to = backToReading(r, "removed")
	}
	http.Redirect(w, r, to, 303)
}
func (a *App) importOPML(w http.ResponseWriter, r *http.Request) {
	u := current(r).User
	group := scope(r)
	if group && !u.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	f, _, err := r.FormFile("opml")
	if err != nil {
		a.bad(w, r, "Choose an OPML file to import")
		return
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxOPMLBytes+1))
	if err != nil {
		a.bad(w, r, "Could not read this file")
		return
	}
	feeds, err := ParseOPML(b)
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	if err = a.Store.Subscribe(r.Context(), u.ID, feeds, group); err != nil {
		a.bad(w, r, err.Error())
		return
	}
	a.StartRefresh(u.ID, false)
	to := "/sources?notice=imported"
	if group {
		to += "&scope=household"
	}
	http.Redirect(w, r, to, 303)
}
func (a *App) exportOPML(w http.ResponseWriter, r *http.Request) {
	feeds, err := a.Store.Feeds(r.Context(), current(r).User.ID, false)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	b, err := EncodeOPML(feeds)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="tidings.opml"`)
	_, _ = w.Write(b)
}
func (a *App) export(w http.ResponseWriter, r *http.Request) {
	data, err := a.Store.Export(r.Context(), current(r).User)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		a.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="tidings.json"`)
	_, _ = w.Write(b)
}

func (a *App) account(w http.ResponseWriter, r *http.Request) {
	a.accountPage(w, r, "account", "Your account")
}

// Owner actions return to the page that supplied the form. Only these two
// local destinations are allowed; no submitted URL is reflected in a redirect.
func adminReturn(r *http.Request, suffix string) string {
	values := r.PostForm["return_to"]
	if len(values) == 1 {
		target, err := url.Parse(values[0])
		if err == nil && target.Scheme == "" && target.Host == "" && target.Path == "/admin" {
			return "/admin" + suffix
		}
	}
	return "/account" + suffix
}

func (a *App) admin(w http.ResponseWriter, r *http.Request) {
	if !current(r).User.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	a.adminPage(w, r, http.StatusOK, adminTrouble{})
}

// adminPage renders Admin, with an error on the requests limits form.
// adminTrouble is what the Admin page says about a form it turned down.
type adminTrouble struct {
	Limits string
	Search string
	Tried  searchService
}

func (a *App) adminPage(w http.ResponseWriter, r *http.Request, status int, trouble adminTrouble) {
	a.accountPageStatus(w, r, "admin", "Admin settings", status, trouble)
}

const linkRevokedNotice = "Link revoked. It no longer works."

func (a *App) accountPage(w http.ResponseWriter, r *http.Request, kind, title string) {
	a.accountPageStatus(w, r, kind, title, http.StatusOK, adminTrouble{})
}

func (a *App) accountPageStatus(w http.ResponseWriter, r *http.Request, kind, title string, status int, trouble adminTrouble) {
	p := page{Title: title, Kind: kind, Notice: notice(r)}
	var err error
	if p.ShareAccept, err = a.Store.acceptsShares(r.Context(), current(r).User.ID); err != nil {
		a.fail(w, r, err)
		return
	}
	if current(r).User.Owner {
		p.InterestSearchEnabled = a.interestSearch.Load() != nil
		p.Members, err = a.Store.Members(r.Context(), displaytime.New(preferredTimezone(r)))
		if err != nil {
			a.fail(w, r, err)
			return
		}
		p.CatalogCategories, err = a.catalogSettings(r.Context())
		if err != nil {
			a.fail(w, r, err)
			return
		}
		if kind == "admin" {
			if err = a.ownerShareLinks(r, &p); err != nil {
				a.fail(w, r, err)
				return
			}
			if err = a.fillJoinPanel(r, &p, trouble.Limits); err != nil {
				a.fail(w, r, err)
				return
			}
			if p.ReadingHistory, err = a.Store.ReadingDashboardEnabled(r.Context()); err != nil {
				a.fail(w, r, err)
				return
			}
			if p.FrontStatus, err = a.Store.frontStatus(r.Context()); err != nil {
				a.fail(w, r, err)
				return
			}
			if p.ProfileStatus, err = a.profileStatus(r.Context()); err != nil {
				a.fail(w, r, err)
				return
			}
			if p.SearchSetup, err = a.searchSetup(r.Context(), trouble.Tried, trouble.Search); err != nil {
				a.fail(w, r, err)
				return
			}
			if p.WebStatus, err = a.webStatus(r.Context()); err != nil {
				a.fail(w, r, err)
				return
			}
		}
	}
	a.render(w, r, p, status)
}
func (a *App) groupOptin(w http.ResponseWriter, r *http.Request) {
	value := r.PostFormValue("enabled") == "true"
	_, err := a.Store.DB.ExecContext(r.Context(), "UPDATE users SET group_optin=? WHERE id=?", value, current(r).User.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/account", 303)
}
func (a *App) password(w http.ResponseWriter, r *http.Request) {
	u := current(r).User
	confirmed, err := a.Store.currentPasswordMatches(r.Context(), u.ID, r.PostFormValue("current"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if !confirmed {
		a.bad(w, r, "Current password is incorrect")
		return
	}
	if r.PostFormValue("password") != r.PostFormValue("confirm") {
		a.bad(w, r, "New passwords do not match")
		return
	}
	if err := a.Store.SetPassword(r.Context(), u.Username, r.PostFormValue("password")); err != nil {
		a.bad(w, r, err.Error())
		return
	}
	a.cookie(w, a.cookieName(), "", -1)
	http.Redirect(w, r, "/login?notice=password", 303)
}
func (a *App) invite(w http.ResponseWriter, r *http.Request) {
	if !current(r).User.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	base, err := PublicOrigin(a.config.BaseURL, a.config.PlainHTTP)
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	raw, err := a.createInvitation(r)
	if err != nil {
		if errors.Is(err, errInviteLifetime) {
			a.bad(w, r, err.Error())
			return
		}
		a.fail(w, r, err)
		return
	}
	a.renderInvitations(w, r, base+"/join?code="+raw, token.Hash(raw)[:8])
}
func (a *App) clientKey(r *http.Request) string {
	return clientip.NetworkKey(a.config.TrustedProxies.Client(r))
}
func (a *App) login(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		if current(r).User.ID != 0 {
			http.Redirect(w, r, "/", 303)
			return
		}
		a.render(w, r, page{Title: "Welcome back", Kind: "login", Notice: notice(r)}, 200)
		return
	}
	if !a.limit.allow(a.clientKey(r)) {
		a.recordSecurity(r, analytics.RecordRateLimited)
		a.render(w, r, page{Title: "Welcome back", Kind: "login", Error: tooManyAttempts}, http.StatusTooManyRequests)
		return
	}
	id, hash, err := a.Store.checkCredentials(r.Context(), r.PostFormValue("username"), r.PostFormValue("password"))
	if errors.Is(err, join.ErrPending) {
		// The password was right, but the account is waiting for an owner:
		// it gets the waiting page, never a session. An expired request
		// fails like a wrong password.
		if a.joinPages.SignedIn(w, r, id) == nil {
			return
		}
		err = ErrCredentials
	}
	if err != nil {
		if !errors.Is(err, ErrCredentials) {
			a.fail(w, r, err)
			return
		}
		a.recordSecurity(r, analytics.RecordFailedSignIn)
		a.render(w, r, page{Title: "Welcome back", Kind: "login", Error: err.Error()}, 401)
		return
	}
	if a.finishFirstFactor(w, r, id, hash) {
		return
	}
	raw, err := a.Store.passwordSession(r.Context(), id, hash)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.cookie(w, a.cookieName(), raw, 30*24*3600)
	a.signedIn(w, r)
}
func (a *App) join(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		a.render(w, r, page{Title: "Join Tidings", Kind: "join", Invite: r.URL.Query().Get("code")}, 200)
		return
	}
	code := r.PostFormValue("code")
	if !a.limit.allow(a.clientKey(r)) {
		a.recordSecurity(r, analytics.RecordRateLimited)
		a.render(w, r, page{Title: "Join Tidings", Kind: "join", Invite: code, Error: tooManyAttempts}, http.StatusTooManyRequests)
		return
	}
	err := a.joinWithCode(r.Context(), code, r.PostFormValue("username"), r.PostFormValue("password"))
	if err != nil {
		if errors.Is(err, ErrInvitation) {
			a.recordSecurity(r, analytics.RecordRejectedToken)
		}
		a.render(w, r, page{Title: "Join Tidings", Kind: "join", Invite: code, Error: err.Error()}, 400)
		return
	}
	http.Redirect(w, r, "/login?notice=joined", 303)
}
func (a *App) logout(w http.ResponseWriter, r *http.Request) {
	_, err := a.Store.DB.ExecContext(r.Context(), "DELETE FROM sessions WHERE token=?", token.Hash(current(r).Session))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.cookie(w, a.cookieName(), "", -1)
	http.Redirect(w, r, "/login", 303)
}

func (a *App) refresh(w http.ResponseWriter, r *http.Request) {
	a.StartRefresh(current(r).User.ID, false)
	http.Redirect(w, r, "/?notice=refresh", 303)
}

func (a *App) forceRefresh(w http.ResponseWriter, r *http.Request) {
	if !current(r).User.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	if !a.startRefresh(0, true, true) {
		a.problem(w, r, http.StatusServiceUnavailable, "The server is shutting down. Try again after it restarts.", nil)
		return
	}
	http.Redirect(w, r, adminReturn(r, "?notice=refresh-all"), http.StatusSeeOther)
}

type RefreshStatus struct {
	Running   bool
	Queued    bool
	Requested bool // this reader's own fetch is pending or running
	NextCheck time.Time
}

const tooManyAttempts = "Too many attempts. Wait 15 minutes, then try again."

func (a *App) RefreshStatus(uid int64) RefreshStatus {
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	// A scheduled run checks only the sources that are due, whoever follows
	// them, so it is not reported to readers as fetching their sources. A
	// reader's own request and an owner's forced run, which checks every
	// source, are.
	mine := uid > 0 && a.refreshRunning && a.refreshCurrent == uid && !a.refreshCurrentAll
	forced := uid > 0 && a.refreshRunning && a.refreshCurrentAll && a.refreshCurrentForce
	own := uid > 0 && a.refreshPending[uid] || mine
	return RefreshStatus{Running: mine || forced, Queued: uid > 0 && (a.refreshAll && a.refreshForce || a.refreshPending[uid]), Requested: own, NextCheck: a.refreshNextCheck}
}

// One worker drains a bounded set of account requests, coalescing duplicates.
func (a *App) StartRefresh(uid int64, all bool) bool {
	return a.startRefresh(uid, all, false)
}

func (a *App) startRefresh(uid int64, all, force bool) bool {
	return a.queueRefresh(uid, all, force, false)
}

// recheck schedules a follow-up even if a forced fetch is already running.
// Image metadata backfill needs this after invalidating older validators.
func (a *App) queueRefresh(uid int64, all, force, recheck bool) bool {
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	if a.ctx.Err() != nil || (!all && uid <= 0) {
		return false
	}
	if all {
		if force && a.refreshCurrentAll && a.refreshCurrentForce && !recheck {
			return true
		}
		a.refreshAll = true
		a.refreshForce = a.refreshForce || force
		// Only a forced run fetches every source; a scheduled run fetches
		// the due ones, so readers' waiting requests stay queued.
		if force {
			a.refreshPending = map[int64]bool{}
		}
	} else if !a.refreshAll || !a.refreshForce {
		if a.refreshPending == nil {
			a.refreshPending = map[int64]bool{}
		}
		a.refreshPending[uid] = true
	}
	if a.refreshRunning {
		return true
	}
	a.refreshRunning = true
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		for {
			a.refreshMu.Lock()
			if a.ctx.Err() != nil {
				a.refreshPending = nil
				a.refreshAll = false
				a.refreshForce = false
				a.refreshRunning = false
				a.refreshCurrent = 0
				a.refreshCurrentAll = false
				a.refreshCurrentForce = false
				a.refreshMu.Unlock()
				return
			}
			// An owner's forced run checks every source, so it goes first and
			// covers every waiting request. Otherwise readers' own requests,
			// such as Refresh or a new source's first fetch, go before a
			// scheduled run: the minute tick queues one while another runs,
			// and readers would otherwise wait behind them back to back.
			uid := int64(0)
			for id := range a.refreshPending {
				uid = id
				break
			}
			all, force := false, false
			switch {
			case a.refreshAll && a.refreshForce:
				all, force = true, true
				uid = 0
				a.refreshAll = false
				a.refreshForce = false
				a.refreshPending = map[int64]bool{}
			case uid != 0:
				delete(a.refreshPending, uid)
			case a.refreshAll:
				all = true
				a.refreshAll = false
			default:
				a.refreshRunning = false
				a.refreshCurrent = 0
				a.refreshCurrentAll = false
				a.refreshCurrentForce = false
				a.refreshMu.Unlock()
				return
			}
			a.refreshCurrent = uid
			a.refreshCurrentAll = all
			a.refreshCurrentForce = force
			a.refreshMu.Unlock()
			a.refreshFeeds(uid, all, force)
		}
	}()
	return true
}
func (a *App) refreshFeeds(uid int64, all, force bool) {
	feeds, err := refreshFeeds(a.ctx, a.Store.DB, uid, all, !all || force, time.Now())
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			slog.Error("list refresh sources", "error", err)
		}
		return
	}
	runPublisherQueues(a.ctx, feeds, func(f Feed) { a.refreshSource(f, force) })
}
func (a *App) Wait() { a.wg.Wait() }

// Flush writes site-health counts still held in memory. Call it on shutdown.
func (a *App) Flush(ctx context.Context) error { return a.monitor.Flush(ctx) }

// recordSecurity counts a security event; a failure is logged and never
// changes the response.
func (a *App) recordSecurity(r *http.Request, record func(context.Context, analytics.Executor, time.Time) error) {
	if err := record(r.Context(), a.Store.DB, time.Now()); err != nil {
		slog.WarnContext(r.Context(), "record security counter", "error", err)
	}
}
func (a *App) Poll(ctx context.Context, interval time.Duration) {
	interval = min(interval, time.Minute)
	if interval <= 0 {
		interval = time.Minute
	}
	a.refreshMu.Lock()
	a.refreshNextCheck = time.Now().Add(interval)
	a.refreshMu.Unlock()
	a.endTrials(ctx, time.Now())
	a.deleteDroppedPages(ctx, time.Now())
	a.guessOldTopics(ctx)
	a.keepSenses(ctx, time.Now())
	a.StartMuteWork()
	a.StartRefresh(0, true)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			a.refreshMu.Lock()
			a.refreshNextCheck = now.Add(interval)
			a.refreshMu.Unlock()
			a.endTrials(ctx, now)
			a.deleteDroppedPages(ctx, now)
			a.guessOldTopics(ctx)
			a.keepSenses(ctx, now)
			a.StartRefresh(0, true)
			a.StartProfileRefresh(now)
			a.StartFrontPages(now)
			a.StartWanderRefresh(now)
			a.StartMuteWork()
			a.expireJoinRequests(ctx)
		}
	}
}
