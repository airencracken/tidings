// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/airencracken/tidings/internal/reader"
)

type fakeFetcher struct {
	mu    sync.Mutex
	asked []string
	feeds map[string][]reader.Entry
}

func (f *fakeFetcher) Fetch(_ context.Context, raw, etag, modified string) (reader.FetchResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, raw)
	if etag != "" || modified != "" {
		return reader.FetchResult{}, errors.New("profiles must fetch afresh")
	}
	entries, ok := f.feeds[raw]
	if !ok {
		return reader.FetchResult{}, errors.New("publisher returned HTTP 403")
	}
	return reader.FetchResult{Feed: reader.ParsedFeed{Entries: entries}}, nil
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readProfiles(t *testing.T, path string) (map[string]reader.TopicProfile, string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var profiles map[string]reader.TopicProfile
	if err := json.Unmarshal(data, &profiles); err != nil {
		t.Fatal(err)
	}
	return profiles, string(data)
}

func TestRunProfilesCatalog(t *testing.T) {
	dir := t.TempDir()
	catalog, out := filepath.Join(dir, "catalog.json"), filepath.Join(dir, "profiles.json")
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	writeJSON(t, catalog, []reader.Suggestion{
		{Title: "Chips", URL: "https://b.example/feed"},
		{Title: "Broken", URL: "https://a.example/feed"},
		{Title: "Empty", URL: "https://c.example/feed"},
	})
	writeJSON(t, out, map[string]reader.TopicProfile{
		"https://a.example/feed":       {Stories: 7, Profiled: "2026-11-01", Headlines: []string{"kept"}},
		"https://removed.example/feed": {Stories: 3, Profiled: "2026-11-01"},
	})
	f := &fakeFetcher{feeds: map[string][]reader.Entry{
		"https://b.example/feed": {{Title: "Inside a vintage chip", Published: now.Add(-time.Hour).Unix()}},
		"https://c.example/feed": {},
	}}
	if err := run(catalog, out, "", 2, f, now); err != nil {
		t.Fatal(err)
	}
	profiles, text := readProfiles(t, out)
	if len(profiles) != 2 {
		t.Fatalf("profiles %v", profiles)
	}
	if got := profiles["https://a.example/feed"]; got.Profiled != "2026-11-01" || got.Headlines[0] != "kept" {
		t.Error("a failed fetch replaced the previous profile", got)
	}
	if got := profiles["https://b.example/feed"]; got.Profiled != "2026-12-17" || got.Headlines[0] != "Inside a vintage chip" {
		t.Error("new profile", got)
	}
	if _, ok := profiles["https://removed.example/feed"]; ok {
		t.Error("a source dropped from the catalog kept its profile")
	}
	if _, ok := profiles["https://c.example/feed"]; ok {
		t.Error("a feed with no stories got a profile")
	}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) != 4 || lines[0] != "{" || lines[3] != "}" || !strings.HasPrefix(lines[1], `"https://a.example/feed": `) || !strings.HasSuffix(lines[1], ",") || strings.HasSuffix(lines[2], ",") {
		t.Errorf("not one sorted source per line:\n%s", text)
	}
	if strings.Contains(text, `"stem"`) {
		t.Error("stems are stored")
	}

	// Again with the same input: the same bytes.
	if err := run(catalog, out, "", 1, f, now); err != nil {
		t.Fatal(err)
	}
	if _, again := readProfiles(t, out); again != text {
		t.Error("profiling twice changed the file")
	}
}

func TestRunOnlyOneSource(t *testing.T) {
	dir := t.TempDir()
	catalog, out := filepath.Join(dir, "catalog.json"), filepath.Join(dir, "profiles.json")
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	writeJSON(t, catalog, []reader.Suggestion{{URL: "https://a.example/feed"}, {URL: "https://b.example/feed"}})
	f := &fakeFetcher{feeds: map[string][]reader.Entry{
		"https://a.example/feed": {{Title: "One", Published: now.Unix()}},
		"https://b.example/feed": {{Title: "Two", Published: now.Unix()}},
	}}
	if err := run(catalog, out, "https://b.example/feed", 4, f, now); err != nil {
		t.Fatal(err)
	}
	if len(f.asked) != 1 || f.asked[0] != "https://b.example/feed" {
		t.Errorf("fetched %v", f.asked)
	}
	if err := run(catalog, out, "https://elsewhere.example/feed", 4, f, now); err == nil || !strings.Contains(err.Error(), "not in the catalog") {
		t.Errorf("an address outside the catalog: %v", err)
	}
}

func TestRunRejectsBadFiles(t *testing.T) {
	dir := t.TempDir()
	catalog, out := filepath.Join(dir, "catalog.json"), filepath.Join(dir, "profiles.json")
	f := &fakeFetcher{}
	now := time.Now()
	if err := run(catalog, out, "", 1, f, now); err == nil {
		t.Error("a missing catalog")
	}
	if err := os.WriteFile(catalog, []byte("[{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(catalog, out, "", 1, f, now); err == nil {
		t.Error("a broken catalog")
	}
	writeJSON(t, catalog, []reader.Suggestion{{URL: "https://a.example/feed"}})
	if err := os.WriteFile(out, []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(catalog, out, "", 1, f, now); err == nil {
		t.Error("broken previous profiles were overwritten")
	}
	if data, _ := os.ReadFile(out); string(data) != "not json" {
		t.Error("the broken file changed")
	}
}

// Many sources come out one per line in address order every time, so a
// re-profile diffs as the sources that changed.
func TestEncodeProfilesSorted(t *testing.T) {
	profiles := map[string]reader.TopicProfile{}
	var want []string
	for i := range 30 {
		url := fmt.Sprintf("https://s%02d.example/feed", i)
		profiles[url] = reader.TopicProfile{Stories: 1, Profiled: "2026-12-17"}
		want = append(want, url)
	}
	for range 5 {
		out, err := encodeProfiles(profiles)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) != len(want)+2 {
			t.Fatalf("%d lines", len(lines))
		}
		for i, url := range want {
			if !strings.HasPrefix(lines[i+1], `"`+url+`": `) {
				t.Fatalf("line %d is %q, want %s", i+1, lines[i+1], url)
			}
		}
	}
}
