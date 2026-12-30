// SPDX-License-Identifier: AGPL-3.0-or-later

// Command topics trains the network that says what a story is about.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"time"

	"github.com/airencracken/tidings/internal/topics"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "topics:", err)
		os.Exit(1)
	}
}

func rows[T any](path string) (map[int]T, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	out := map[int]T{}
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var row [2]json.RawMessage
		var id int
		var value T
		if json.Unmarshal(lines.Bytes(), &row) != nil || json.Unmarshal(row[0], &id) != nil || json.Unmarshal(row[1], &value) != nil {
			continue // a line still being written
		}
		out[id] = value
	}
	return out, lines.Err()
}

func run() error {
	stories := flag.String("stories", "stories.json", "stories")
	marks := flag.String("marks", "nli.jsonl", "chances by story")
	test := flag.String("test", "gemma.jsonl", "topics by story, never trained on")
	rounds := flag.Int("rounds", 12, "times through")
	flag.Parse()
	data, err := os.ReadFile(*stories)
	if err != nil {
		return err
	}
	var all []struct{ Title, Body, File string }
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	taught, err := rows[[]float32](*marks)
	if err != nil {
		return err
	}
	exam, err := rows[[]string](*test)
	if err != nil {
		return err
	}
	var examples []topics.Example
	for id := range all {
		if chances, ok := taught[id]; ok && exam[id] == nil {
			examples = append(examples, topics.Example{Title: all[id].Title, Body: all[id].Body, Topics: chances})
		}
	}
	random := rand.New(rand.NewPCG(1, 2026))
	net, began := topics.New(random), time.Now()
	net.Train(examples, *rounds, random)
	fmt.Printf("%d stories in %s\n", len(examples), time.Since(began).Round(100*time.Millisecond))
	for _, who := range []string{"net", "teacher"} {
		for _, least := range []float32{.3, .5, .7} {
			first, some, shown, right, n := 0, 0, 0, 0, 0
			for id, want := range exam {
				chances := net.Judge(all[id].Title, all[id].Body)
				if who == "teacher" {
					if chances = taught[id]; chances == nil {
						continue
					}
				}
				n++
				got := topics.Best(chances, least, 3)
				if len(got) > 0 {
					some++
					if slices.Contains(want, got[0]) {
						first++
					}
				}
				for _, g := range got {
					shown++
					if slices.Contains(want, g) {
						right++
					}
				}
			}
			fmt.Printf("%-8s at %.1f: %d stories, %.0f%% get a topic, first right %.0f%%, all right %.0f%%, %.1f each\n", who, least, n, 100*float64(some)/float64(max(1, n)), 100*float64(first)/float64(max(1, some)), 100*float64(right)/float64(max(1, shown)), float64(shown)/float64(max(1, some)))
		}
	}
	return nil
}
