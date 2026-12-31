package reader

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/airencracken/comfylib/websearch"
	"golang.org/x/net/publicsuffix"
)

const (
	maxInterestLength        = 200
	maxInterestSites         = 8
	maxFeedsPerSite          = 2
	interestPreviewHeadlines = 3
	interestSearchLimit      = 10 * time.Second
)

type webSearcher interface {
	Search(context.Context, string) ([]string, error)
}

type interestSearch struct {
	providers []*interestProvider
	slots     chan struct{}
}

type interestProvider struct {
	ID, Name string
	search   webSearcher
	health   atomic.Uint32
}

type interestResult struct {
	Title, URL, Publisher string
	Reason                string
	matchScore            int
	Headlines             []Entry
	// Rate is how often the feed posts, from the stories just fetched.
	Rate       string
	FollowedID int64
}

func newInterestSearch(config Config) (*interestSearch, error) {
	search := &interestSearch{slots: make(chan struct{}, 2)}
	if config.SearXNGURL != "" {
		provider, err := websearch.NewSearXNG(config.SearXNGURL, "")
		if err != nil {
			return nil, fmt.Errorf("TIDINGS_SEARXNG_URL: %w", err)
		}
		search.providers = append(search.providers, &interestProvider{ID: "searxng", Name: "SearXNG", search: provider})
	}
	for _, setting := range []struct {
		id, name, variable, key string
		newProvider             func(string) (*websearch.Provider, error)
	}{
		{"brave", "Brave Search", "TIDINGS_BRAVE_API_KEY", config.BraveAPIKey, websearch.NewBrave},
		{"kagi", "Kagi", "TIDINGS_KAGI_API_KEY", config.KagiAPIKey, websearch.NewKagi},
	} {
		if setting.key == "" {
			continue
		}
		provider, err := setting.newProvider(setting.key)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", setting.variable, err)
		}
		search.providers = append(search.providers, &interestProvider{ID: setting.id, Name: setting.name, search: provider})
	}
	if config.SearXNGEngines != "" {
		if err := search.addSearXNGEngines(config.SearXNGURL, config.SearXNGEngines); err != nil {
			return nil, err
		}
	}
	if len(search.providers) == 0 {
		return nil, nil
	}
	return search, nil
}

func (s *interestSearch) addSearXNGEngines(endpoint, raw string) error {
	if endpoint == "" {
		return errors.New("TIDINGS_SEARXNG_ENGINES requires TIDINGS_SEARXNG_URL")
	}
	engines := strings.Split(raw, ",")
	if len(engines) > 12 {
		return errors.New("TIDINGS_SEARXNG_ENGINES accepts up to 12 engine names")
	}
	names := map[string]string{}
	for _, p := range websearch.BrowserProviders() {
		names[p.ID] = p.Name
	}
	seen := make(map[string]bool, len(engines))
	for _, engine := range engines {
		engine = strings.TrimSpace(engine)
		if engine == "" || seen[engine] {
			return errors.New("TIDINGS_SEARXNG_ENGINES requires distinct engine names")
		}
		seen[engine] = true
		provider, err := websearch.NewSearXNG(endpoint, engine)
		if err != nil {
			return fmt.Errorf("TIDINGS_SEARXNG_ENGINES: %w", err)
		}
		name := names[engine]
		if name == "" {
			name = engine
		}
		s.providers = append(s.providers, &interestProvider{ID: "searxng:" + engine, Name: name + " via SearXNG", search: provider})
	}
	return nil
}

func (s *interestSearch) selectProvider(values []string) *interestProvider {
	if len(values) == 0 {
		return s.providers[0]
	}
	if len(values) == 1 {
		for _, p := range s.providers {
			if values[0] == p.ID {
				return p
			}
		}
	}
	return nil
}

func readInterest(values []string) (string, error) {
	if len(values) == 1 {
		query := strings.TrimSpace(values[0])
		if query != "" && utf8.ValidString(query) && utf8.RuneCountInString(query) <= maxInterestLength &&
			!strings.ContainsFunc(query, unicode.IsControl) {
			return query, nil
		}
	}
	return "", errors.New("Enter an interest of up to 200 characters on one line")
}

func publisherDomain(host string) string {
	host = strings.TrimSuffix(host, ".")
	if domain, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return domain
	}
	return host
}

func (s *interestProvider) candidates(ctx context.Context, query string) ([]string, error) {
	results, err := s.search.Search(ctx, query+" RSS")
	if err != nil {
		return nil, err
	}
	addresses := make([]string, 0, maxInterestSites)
	seen := map[string]bool{}
	for _, item := range results {
		address, err := WebURL(item)
		if err != nil {
			continue
		}
		u, _ := url.Parse(address)
		domain := publisherDomain(u.Hostname())
		if seen[domain] {
			continue
		}
		seen[domain] = true
		addresses = append(addresses, address)
		if len(addresses) == maxInterestSites {
			break
		}
	}
	return addresses, nil
}

func (f *Fetcher) interestFeed(ctx context.Context, address string) interestResult {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	u, _ := url.Parse(address)
	home := url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/"}
	feeds, direct, err := f.discoverPage(ctx, address)
	if err != nil && home.String() != address {
		// Article pages sometimes omit the feed links found on the home page.
		feeds, direct, _ = f.discoverPage(ctx, home.String())
	}
	feedURLs := make([]string, 0, maxFeedsPerSite+1)
	for _, feed := range feeds {
		if commentFeedAddress(feed.URL) {
			continue
		}
		feedURLs = append(feedURLs, feed.URL)
		if len(feedURLs) == maxFeedsPerSite {
			break
		}
	}
	home.Path = "/feed/"
	if !slices.Contains(feedURLs, home.String()) {
		feedURLs = append(feedURLs, home.String())
	}
	for _, address := range feedURLs {
		var result FetchResult
		if direct != nil && address == feeds[0].URL {
			result.Feed = *direct
			result.Address = address
		} else {
			fetched, err := f.Fetch(ctx, address, "", "")
			if err != nil {
				continue
			}
			result = fetched
		}
		if len(result.Feed.Entries) == 0 {
			continue
		}
		if commentFeedAddress(result.Address) || strings.HasPrefix(strings.ToLower(result.Feed.Title), "comments for ") {
			continue
		}
		u, _ := url.Parse(result.Address)
		rate := livePostingRate(result.Feed.Entries, time.Now())
		headlines := make([]Entry, 0, interestPreviewHeadlines)
		for _, item := range recentHeadlines(result.Feed.Entries, interestPreviewHeadlines) {
			headlines = append(headlines, Entry{Title: item.Title, URL: item.URL, Published: item.Published})
		}
		return interestResult{
			Title: result.Feed.Title, URL: result.Address, Publisher: publisherDomain(u.Hostname()),
			Headlines: headlines, Rate: rate,
		}
	}
	return interestResult{}
}

func commentFeedAddress(address string) bool {
	u, _ := url.Parse(address)
	path := "/" + strings.Trim(u.Path, "/") + "/"
	return strings.Contains(path, "/comments/feed/") || strings.Contains(path, "/feeds/comments/") ||
		strings.HasPrefix(u.Query().Get("feed"), "comments-")
}

func (a *App) searchInterest(w http.ResponseWriter, r *http.Request) {
	group := scope(r)
	if group && !current(r).User.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	search := a.interestSearch.Load()
	if search == nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	query, err := readInterest(r.PostForm["interest"])
	if err != nil {
		a.bad(w, r, err.Error())
		return
	}
	provider := search.selectProvider(r.PostForm["provider"])
	if provider == nil {
		a.bad(w, r, "Choose a configured search provider")
		return
	}
	p := page{Title: "Find feeds by interest", Kind: "interest-results", GroupScope: group, InterestQuery: query, InterestProviderID: provider.ID}
	select {
	case search.slots <- struct{}{}:
		defer func() { <-search.slots }()
	default:
		p.Error = "Feed search is busy. Try again in a moment."
		a.render(w, r, p, http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), interestSearchLimit)
	defer cancel()
	addresses, err := provider.candidates(ctx, query)
	provider.recordHealth(err)
	if err != nil {
		p.Error = "The search service is unavailable. Try again or add a feed by website address."
		a.render(w, r, p, http.StatusBadGateway)
		return
	}
	feeds, err := a.Store.Feeds(r.Context(), current(r).User.ID, group)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	p.InterestResults = a.resolveInterestFeeds(ctx, addresses, feeds)
	rankInterestFeeds(p.InterestResults, query)
	p.InterestCanFollow = slices.ContainsFunc(p.InterestResults, func(result interestResult) bool { return result.FollowedID == 0 })
	a.render(w, r, p, http.StatusOK)
}

func (a *App) followInterest(w http.ResponseWriter, r *http.Request) {
	u, group := current(r).User, scope(r)
	if group && !u.Owner {
		a.problem(w, r, http.StatusForbidden, "", nil)
		return
	}
	if a.interestSearch.Load() == nil {
		a.problem(w, r, http.StatusNotFound, "", nil)
		return
	}
	addresses := r.PostForm["url"]
	if len(addresses) == 0 || len(addresses) > maxInterestSites {
		a.bad(w, r, "Choose one or more feeds from the results")
		return
	}
	feeds := make([]Feed, 0, len(addresses))
	for _, address := range addresses {
		feeds = append(feeds, Feed{URL: address})
	}
	if err := a.Store.Subscribe(r.Context(), u.ID, feeds, group); err != nil {
		a.bad(w, r, err.Error())
		return
	}
	a.StartRefresh(u.ID, false)
	if !group && discoveryPage(r) != "" {
		http.Redirect(w, r, afterFollowing(r, "feeds-followed"), http.StatusSeeOther)
		return
	}
	values := url.Values{"notice": {"feeds-followed"}}
	if group {
		values.Set("scope", "household")
	}
	target := url.URL{Path: "/sources", RawQuery: values.Encode()}
	http.Redirect(w, r, target.String(), http.StatusSeeOther)
}

func (a *App) resolveInterestFeeds(ctx context.Context, addresses []string, followed []Feed) []interestResult {
	results := make([]interestResult, len(addresses))
	var wg sync.WaitGroup
	for i, address := range addresses {
		wg.Go(func() { results[i] = a.Fetcher.interestFeed(ctx, address) })
	}
	wg.Wait()
	followedIDs := map[string]int64{}
	for _, feed := range followed {
		followedIDs[feed.URL] = feed.ID
	}
	seen := map[string]bool{}
	found := results[:0]
	for _, result := range results {
		if result.URL == "" || seen[result.Publisher] {
			continue
		}
		seen[result.Publisher] = true
		result.FollowedID = followedIDs[result.URL]
		found = append(found, result)
	}
	return found
}

// Prefer feeds with direct evidence of the requested interest. Keep the
// search provider's ordering for feeds with the same amount of evidence.
func rankInterestFeeds(results []interestResult, phrase string) {
	interests := readingInterests([]string{phrase})
	if len(interests) == 0 {
		return
	}
	for i := range results {
		result := &results[i]
		if _, score := bestInterest(interests, result.Title, ""); score > 0 {
			result.matchScore = interestPreviewHeadlines + 1
			result.Reason = "Matches the feed title"
			continue
		}
		for _, story := range result.Headlines {
			if _, score := bestInterest(interests, story.Title, ""); score > 0 {
				result.matchScore++
			}
		}
		if result.matchScore > 0 {
			result.Reason = "Matches recent headlines"
		}
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].matchScore > results[j].matchScore })
}

func interestTags(feeds []Feed) []string {
	seen := map[string]bool{}
	var tags []string
	for _, feed := range feeds {
		for _, tag := range feed.Tags {
			if !seen[tag] {
				seen[tag] = true
				tags = append(tags, tag)
			}
		}
	}
	sort.Strings(tags)
	return tags
}
