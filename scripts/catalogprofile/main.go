// SPDX-License-Identifier: AGPL-3.0-or-later

// Command catalogprofile fetches every catalog feed once and writes what
// each source's recent stories are about, how often it posts and a few
// headlines, for discovery to match readers against. Run it when curating
// the catalog or before a release:
//
//	go run ./scripts/catalogprofile
//
// It uses Tidings' own fetcher, which reaches only public addresses. A
// source that cannot be fetched keeps its previous profile, so one bad day
// for a publisher does not empty its card.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/airencracken/tidings/internal/reader"
)

func main() {
	catalogPath := flag.String("catalog", "internal/reader/catalog.json", "catalog to profile")
	outPath := flag.String("out", "internal/reader/catalog_profiles.json", "profiles to write")
	workers := flag.Int("workers", 8, "feeds fetched at once")
	only := flag.String("only", "", "profile just this feed address, keeping the others")
	flag.Parse()
	if err := run(*catalogPath, *outPath, *only, *workers, reader.NewFetcher(), time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "catalogprofile:", err)
		os.Exit(1)
	}
}

// encodeProfiles writes one source per line, sorted by address, so a
// re-profile shows up in review as the sources that changed.
func encodeProfiles(profiles map[string]reader.TopicProfile) ([]byte, error) {
	urls := make([]string, 0, len(profiles))
	for url := range profiles {
		urls = append(urls, url)
	}
	slices.Sort(urls)
	var b bytes.Buffer
	b.WriteString("{\n")
	for i, url := range urls {
		key, err := json.Marshal(url)
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(profiles[url])
		if err != nil {
			return nil, err
		}
		b.Write(key)
		b.WriteString(": ")
		b.Write(value)
		if i < len(urls)-1 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	b.WriteString("}\n")
	return b.Bytes(), nil
}

type fetcher interface {
	Fetch(ctx context.Context, raw, etag, modified string) (reader.FetchResult, error)
}

func run(catalogPath, outPath, only string, workers int, f fetcher, now time.Time) error {
	data, err := os.ReadFile(catalogPath)
	if err != nil {
		return err
	}
	var catalog []reader.Suggestion
	if err := json.Unmarshal(data, &catalog); err != nil {
		return fmt.Errorf("read %s: %w", catalogPath, err)
	}
	profiles := map[string]reader.TopicProfile{}
	if old, err := os.ReadFile(outPath); err == nil {
		if err := json.Unmarshal(old, &profiles); err != nil {
			return fmt.Errorf("read %s: %w", outPath, err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	var urls []string
	listed := map[string]bool{}
	for _, item := range catalog {
		listed[item.URL] = true
		if only == "" || item.URL == only {
			urls = append(urls, item.URL)
		}
	}
	if only != "" && len(urls) == 0 {
		return fmt.Errorf("%s is not in the catalog", only)
	}
	// Sources dropped from the catalog lose their profiles.
	for url := range profiles {
		if !listed[url] {
			delete(profiles, url)
		}
	}
	var mu sync.Mutex
	var failed []string
	jobs := make(chan string)
	var wg sync.WaitGroup
	for range max(1, workers) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for url := range jobs {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				result, err := f.Fetch(ctx, url, "", "")
				cancel()
				mu.Lock()
				if err != nil || len(result.Feed.Entries) == 0 {
					failed = append(failed, fmt.Sprintf("%s: %v", url, err))
				} else {
					profiles[url] = reader.ProfileStories(result.Feed.Entries, now)
				}
				mu.Unlock()
			}
		}()
	}
	for _, url := range urls {
		jobs <- url
	}
	close(jobs)
	wg.Wait()
	out, err := encodeProfiles(profiles)
	if err != nil {
		return err
	}
	if err := os.WriteFile(outPath, out, 0o644); err != nil {
		return err
	}
	slices.Sort(failed)
	for _, line := range failed {
		fmt.Fprintln(os.Stderr, "kept the previous profile for", line)
	}
	fmt.Printf("profiled %d of %d sources\n", len(urls)-len(failed), len(urls))
	return nil
}
