// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"fmt"
	"github.com/airencracken/comfylib/csp"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/quick"
	"time"
)

// cspDirectives splits a policy into directive names, in order.
func cspDirectives(policy string) []string {
	var names []string
	for _, part := range strings.Split(policy, ";") {
		if fields := strings.Fields(part); len(fields) > 0 {
			names = append(names, fields[0])
		}
	}
	return names
}

// plainHostSource is an http host-source made only of lowercase letters,
// digits, dots, hyphens and underscores, or a bracketed IPv6 literal, with an
// optional decimal port: nothing that could end the directive.
var plainHostSource = regexp.MustCompile(`^http://([a-z0-9._-]+|\[[0-9a-f:.]+\])(:[0-9]+)?$`)

// assertPolicyShape checks that a story policy is the base policy, optionally
// followed by exactly one media-src directive whose sources are a single
// host-source and https:.
func assertPolicyShape(t *testing.T, address, policy string) {
	t.Helper()
	if policy == basePolicy {
		return
	}
	rest, ok := strings.CutPrefix(policy, basePolicy+"; media-src ")
	if !ok {
		t.Fatalf("%q: policy does not extend the base policy: %q", address, policy)
	}
	if strings.ContainsAny(rest, ";,'\"*\r\n\t\x00") {
		t.Fatalf("%q: media-src carries separators: %q", address, rest)
	}
	sources := strings.Fields(rest)
	if len(sources) == 1 && sources[0] == "https:" {
		return
	}
	if len(sources) != 2 || sources[1] != "https:" || !strings.HasPrefix(sources[0], "http://") {
		t.Fatalf("%q: unexpected media sources %q", address, sources)
	}
	if !plainHostSource.MatchString(sources[0]) {
		t.Fatalf("%q: media host %q is not a plain host", address, sources[0])
	}
	want := append(cspDirectives(basePolicy), "media-src")
	if got := cspDirectives(policy); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%q: directives %v, want %v", address, got, want)
	}
}

func TestStoryPolicyRefusesHostsThatEndMediaSrc(t *testing.T) {
	for _, address := range []string{
		"http://a.example.org;frame-src/a.mp3",
		"http://a.example.org;frame-src:80/a.mp3",
		"http://x;frame-src/a.mp3",
		"http://a.example.org;script-src*/a.mp3",
		"http://a.example.org,evil/a.mp3",
		"http://a.example.org'/a.mp3",
		"http://a.example.org*/a.mp3",
		"http://*.example.org/a.mp3",
		"http://a.b$c/a.mp3",
		"http://a.example.org:/a.mp3",
		"http://a.example.org:8o/a.mp3",
		"http://-a.example.org/a.mp3",
		"http://a..example.org/a.mp3",
		"http://[fe80::1%25eth0]/a.mp3",
		"http://[::1/a.mp3",
		"http://[1.2.3.4]/a.mp3",
		"http://user@a.example.org/a.mp3",
		"https://a.example.org;frame-src/a.mp3",
		"javascript:alert(1)",
		"data:audio/mpeg;base64,AAAA",
		"http:opaque;frame-src",
		"http://" + strings.Repeat("a.", 130) + "org/a.mp3",
	} {
		policy, ok := storyPolicy(address)
		if ok || policy != basePolicy {
			t.Errorf("%q: playable=%v policy=%q", address, ok, policy)
		}
	}
}

// TestStoryPolicyKeepsLooseHostsInsideMediaSrc covers hosts csp.Origin
// accepts although they are not valid DNS names or ports. A browser ignores
// such a source, so at worst plain-HTTP media does not load; what matters is
// that nothing can end media-src or add a directive.
func TestStoryPolicyKeepsLooseHostsInsideMediaSrc(t *testing.T) {
	for _, address := range []string{
		"http://a.example.org:0/a.mp3",
		"http://a.example.org:65536/a.mp3",
		"http://a.example.org./a.mp3",
		"http://a-.example.org/a.mp3",
		"http://a_b.example.org/a.mp3",
		"http://" + strings.Repeat("a", 64) + ".example.org/a.mp3",
	} {
		policy, _ := storyPolicy(address)
		assertPolicyShape(t, address, policy)
	}
}

func TestStoryPolicyAcceptsPlainHosts(t *testing.T) {
	for address, want := range map[string]string{
		"http://audio.example.org/a.mp3":              "http://audio.example.org https:",
		"http://Audio.Example.ORG/a.mp3":              "http://audio.example.org https:",
		"http://audio.example.org:8080/a.mp3":         "http://audio.example.org:8080 https:",
		"http://93.184.216.34/a.mp3":                  "http://93.184.216.34 https:",
		"http://[2606:2800:220:1::]/a.mp3":            "http://[2606:2800:220:1::] https:",
		"http://[2606:2800:220:1::]:81/a.mp3":         "http://[2606:2800:220:1::]:81 https:",
		"https://cdn.example.org/a.mp3":               "https:",
		"https://xn--bcher-kva.example/a.mp3":         "https:",
		"http://a-b.c-d.example/x.mp3?y=1#z":          "http://a-b.c-d.example https:",
		"http://" + strings.Repeat("a", 63) + ".org/": "http://" + strings.Repeat("a", 63) + ".org https:",
	} {
		policy, ok := storyPolicy(address)
		if !ok || policy != basePolicy+"; media-src "+want {
			t.Errorf("%q: playable=%v policy=%q", address, ok, policy)
		}
	}
}

func TestEpisodeURLRefusesHostsThatCannotBeNamedInPolicy(t *testing.T) {
	for _, raw := range []string{"http://a.example.org;frame-src/a.mp3", "http://a.example.org,b/a.mp3", "http://a.example.org*/a.mp3", "http://a b.example.org/a.mp3"} {
		if got, ok := episodeURL(raw, "https://feeds.example.org/feed.xml"); ok {
			t.Errorf("%q accepted as %q", raw, got)
		}
	}
	feed := `<?xml version="1.0"?><rss><channel><title>Radio</title><item><title>Injected</title><link>https://example.org/1</link><enclosure url="http://a.example.org;frame-src/a.mp3" type="audio/mpeg"/></item></channel></rss>`
	parsed, err := ParseFeed([]byte(feed), "https://radio.example.org/feed.xml", time.Now())
	if err != nil || len(parsed.Entries) != 1 {
		t.Fatal(parsed, err)
	}
	if parsed.Entries[0].AudioURL != "" {
		t.Fatalf("parser kept %q", parsed.Entries[0].AudioURL)
	}
}

// TestStoryPageDropsPlayerForUnsafeEpisodeHost covers rows stored before the
// parser refused such hosts: the page must keep the base policy and render
// no player or link.
func TestStoryPageDropsPlayerForUnsafeEpisodeHost(t *testing.T) {
	h, _, episodeID, _ := podcastFixture(t)
	if _, err := h.store.DB.Exec(`UPDATE entries SET audio_url=? WHERE id=?`, "http://a.example.org;frame-src/a.mp3", episodeID); err != nil {
		t.Fatal(err)
	}
	w := h.request(2, http.MethodGet, fmt.Sprintf("/story/%d", episodeID), nil)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	if csp := w.Header().Get("Content-Security-Policy"); csp != basePolicy {
		t.Fatalf("policy %q", csp)
	}
	body := w.Body.String()
	if strings.Contains(body, "<audio") || strings.Contains(body, "frame-src") || strings.Contains(body, "listening.js") {
		t.Fatal("unsafe episode still rendered a player")
	}
	if got := len(w.Header().Values("Content-Security-Policy")); got != 1 {
		t.Fatalf("%d policy headers", got)
	}
}

func TestStoryPolicyShapeProperty(t *testing.T) {
	// Hosts are drawn from host characters mixed with every character CSP
	// treats specially, so both outcomes occur often.
	const alphabet = "ab9-.-.;,*'\"[]:% _"
	check := func(picks []byte, plain bool) bool {
		var host strings.Builder
		for _, p := range picks {
			host.WriteByte(alphabet[int(p)%len(alphabet)])
		}
		scheme := "https"
		if plain {
			scheme = "http"
		}
		address := scheme + "://" + host.String() + "/a.mp3"
		policy, ok := storyPolicy(address)
		assertPolicyShape(t, address, policy)
		if ok && strings.ContainsAny(host.String(), ";,*'\"% ") {
			return false
		}
		return ok == (policy != basePolicy)
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 5000}); err != nil {
		t.Fatal(err)
	}
}

func FuzzStoryPolicy(f *testing.F) {
	for _, seed := range []string{"http://audio.example.org/a.mp3", "http://a.example.org;frame-src/a.mp3", "http://[2606:2800:220:1::]:81/a", "https://cdn.example.org/a.mp3", "http://a.b,c/", "http://x:65535/", ""} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, address string) {
		policy, ok := storyPolicy(address)
		if ok == (policy == basePolicy) {
			t.Fatalf("%q: playable=%v but policy %q", address, ok, policy)
		}
		assertPolicyShape(t, address, policy)
		if u, err := url.Parse(address); ok && (err != nil || u.Scheme != "http" && u.Scheme != "https") {
			t.Fatalf("%q played inline", address)
		}
	})
}

// TestEveryEpisodeAddressCanBeNamedInPolicy checks the claim episodeURL
// relies on: any address WebURL accepts is one csp.Origin can name, so an
// accepted episode never loses its player to the story page's policy.
func TestEveryEpisodeAddressCanBeNamedInPolicy(t *testing.T) {
	// Mostly characters a host may hold, with a scattering of ones it may
	// not, so a good share of addresses is accepted and the rest probe the
	// edges.
	const usual = "ab9-.xn"
	unusual := []rune("_~;,*'\"[]:%@ !$&()+=/?#\\\x00\u00e9\u0430\u00ad")
	accepted := 0
	check := func(picks []byte, plain bool, port uint16) bool {
		var host strings.Builder
		for _, p := range picks {
			if p < 230 {
				host.WriteByte(usual[int(p)%len(usual)])
			} else {
				host.WriteRune(unusual[int(p)%len(unusual)])
			}
		}
		scheme := "https://"
		if plain {
			scheme = "http://"
		}
		raw := scheme + host.String() + ".example.org"
		if port%3 == 0 {
			raw += ":" + strconv.Itoa(int(port))
		}
		raw += "/episode.mp3"
		clean, ok := episodeURL(raw, "https://feeds.example.org/feed.xml")
		if !ok {
			return true
		}
		accepted++
		if _, err := csp.Origin(clean); err != nil {
			t.Logf("%q accepted as %q but csp.Origin refuses it: %v", raw, clean, err)
			return false
		}
		policy, playable := storyPolicy(clean)
		return playable && policy != basePolicy
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 20000}); err != nil {
		t.Fatal(err)
	}
	if accepted < 500 {
		t.Fatalf("only %d of 20000 generated addresses were accepted; the property checked too little", accepted)
	}
	t.Logf("%d generated episode addresses accepted", accepted)
	for _, raw := range []string{"http://xn--bcher-kva.example.org/a.mp3", "http://[2606:2800:220:1::]/a.mp3", "http://93.184.216.34:80/a.mp3", "https://a-b.example.org:443/a.mp3"} {
		clean, ok := episodeURL(raw, "")
		if !ok {
			t.Fatalf("%q refused", raw)
		}
		if _, playable := storyPolicy(clean); !playable {
			t.Fatalf("%q accepted as %q but cannot play", raw, clean)
		}
	}
}
