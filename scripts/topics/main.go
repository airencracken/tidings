// SPDX-License-Identifier: AGPL-3.0-or-later

// Command topics trains the network that says what a story is about.
package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/crc32"
	"io"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/airencracken/tidings/internal/topics"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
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

// readVectors reads words with their numbers, one word to a line.
func readVectors(path string, most int) (words []string, meanings [][]float32, err error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = file.Close() }()
	lines := bufio.NewScanner(file)
	for len(words) < most && lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) < 2 {
			return nil, nil, fmt.Errorf("%s: line %d has no numbers", path, len(words)+1)
		}
		row := make([]float32, len(fields)-1)
		for i, f := range fields[1:] {
			v, err := strconv.ParseFloat(f, 32)
			if err != nil {
				return nil, nil, err
			}
			row[i] = float32(v)
		}
		words, meanings = append(words, fields[0]), append(meanings, row)
	}
	return words, meanings, lines.Err()
}

// readFixes reads corrections that a member downloaded from Tidings.
func readFixes(path string) ([]topics.Example, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	var out []topics.Example
	in := json.NewDecoder(file)
	for {
		var fix struct {
			Title, Body string
			Topics      []string
		}
		if err := in.Decode(&fix); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, err
		}
		chances := make([]float32, len(topics.Names))
		for _, topic := range fix.Topics {
			at := slices.Index(topics.Names, topic)
			if at < 0 {
				return nil, fmt.Errorf("%s: no topic is called %q", path, topic)
			}
			chances[at] = 1
		}
		out = append(out, topics.Example{Title: fix.Title, Body: fix.Body, Topics: chances})
	}
}

func save(path string, net *topics.Net) error {
	var small bytes.Buffer
	pack, err := gzip.NewWriterLevel(&small, gzip.BestCompression)
	if err != nil {
		return err
	}
	if _, err := pack.Write(net.Pack()); err != nil {
		return err
	}
	if err := pack.Close(); err != nil {
		return err
	}
	return os.WriteFile(path, small.Bytes(), 0o644)
}

type story struct{ Title, Body, File string }

// score prints how often answers agree with the exam's.
func score(out io.Writer, who string, exam map[int][]string, answer func(id int) []float32) {
	for _, least := range []float32{.3, .5, .9} {
		first, some, shown, right, n := 0, 0, 0, 0, 0
		for id, want := range exam {
			chances := answer(id)
			if chances == nil {
				continue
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
		share := func(a, b int) float64 { return 100 * float64(a) / float64(max(1, b)) }
		_, _ = fmt.Fprintf(out, "%-8s at %.1f: %d stories, %.0f%% get a topic, first right %.0f%%, all right %.0f%%\n", who, least, n, share(some, n), share(first, some), share(right, shown))
	}
}

func run(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("topics", flag.ContinueOnError)
	stories := flags.String("stories", "stories.json", "stories")
	marks := flags.String("marks", "labels-final.jsonl", "how sure the teacher is of each topic, by story")
	test := flags.String("test", "gemma.jsonl", "topics by story, never trained on")
	rounds := flags.Int("rounds", 5, "times through")
	unseen := flags.Bool("unseen", false, "leave a quarter of the sources out, and test on those only")
	vectors := flags.String("vectors", "", "GloVe word vectors to start from")
	common := flags.Int("common", 40000, "how many of the commonest words to start with")
	write := flags.String("write", "", "where to put the net")
	if err := flags.Parse(args); err != nil {
		return err
	}
	data, err := os.ReadFile(*stories)
	if err != nil {
		return err
	}
	var all []story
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
	for id := range exam {
		if id < 0 || id >= len(all) {
			return fmt.Errorf("%s: there is no story %d", *test, id)
		}
	}
	var examples []topics.Example
	for id, s := range all {
		if *unseen {
			if crc32.ChecksumIEEE([]byte(s.File))%4 == 0 {
				continue
			}
			delete(exam, id)
		}
		if chances := taught[id]; len(chances) == len(topics.Names) && exam[id] == nil {
			examples = append(examples, topics.Example{Title: s.Title, Body: s.Body, Topics: chances})
		}
	}
	for _, path := range flags.Args() {
		fixes, err := readFixes(path)
		if err != nil {
			return err
		}
		// What a person says counts for more than the teacher.
		for range 10 {
			examples = append(examples, fixes...)
		}
	}
	random := rand.New(rand.NewPCG(1, 2026))
	net, began := topics.New(random), time.Now()
	if *vectors != "" {
		words, meanings, err := readVectors(*vectors, *common)
		if err != nil {
			return err
		}
		net.Start(words, meanings, .6)
	}
	net.Train(examples, *rounds, random)
	_, _ = fmt.Fprintf(out, "%d stories in %s\n", len(examples), time.Since(began).Round(100*time.Millisecond))
	if net, err = topics.Unpack(net.Pack()); err != nil { // as Tidings uses it
		return err
	}
	score(out, "net", exam, func(id int) []float32 { return net.Judge(all[id].Title, all[id].Body) })
	score(out, "teacher", exam, func(id int) []float32 { return taught[id] })
	if *write == "" {
		return nil
	}
	return save(*write, net)
}
