// SPDX-License-Identifier: AGPL-3.0-or-later

// Command names trains the network that finds names in stories, and lists
// what it finds. Run it from the root of the repository:
//
//	go run ./scripts/names train -out internal/names/net.bin.gz marked.json...
//	go run ./scripts/names check -net internal/names/net.bin.gz marked.json...
//	go run ./scripts/names list -net internal/names/net.bin.gz stories.json
//
// A file ending in .jsonl holds readers' fixes, as downloaded from Tidings:
// one {"sentence", "start", "end", "kind"} object a line, offsets in bytes.
//
// marked.json holds [sentence, [[start, end, label, score], ...]] rows with
// offsets in characters. stories.json holds {source, title, body} rows.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"time"

	"github.com/airencracken/tidings/internal/names"
)

var labels = map[string]names.Kind{
	"person": names.Person, "organization": names.Organization, "company": names.Organization, "location": names.Place,
	"product": names.Thing, "software": names.Thing, "video game, film or book": names.Thing, "event": names.Thing,
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "names:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "train":
			return train(args[1:])
		case "check":
			return check(args[1:])
		case "list":
			return list(args[1:])
		}
	}
	return fmt.Errorf("choose train, check or list")
}

// fixKinds are the kinds in a file of fixes.
var fixKinds = map[string]names.Kind{"none": names.None, "person": names.Person, "organization": names.Organization, "place": names.Place, "thing": names.Thing}

// fixTimes is how often each fix is repeated, since one reader's few fixes
// would be lost among a hundred thousand sentences.
const fixTimes = 10

// readFixes reads the fixes that say what a name is. One that says two names
// are the same teaches the net nothing.
func readFixes(path string, data []byte) ([]names.Marked, error) {
	var out []names.Marked
	line := 0
	for row := range bytes.Lines(data) {
		line++
		if len(bytes.TrimSpace(row)) == 0 {
			continue
		}
		var fix struct {
			Sentence, Kind string
			Start, End     int
		}
		if err := json.Unmarshal(row, &fix); err != nil {
			return nil, fmt.Errorf("read %s, line %d: %w", path, line, err)
		}
		if fix.Kind == "same" {
			continue
		}
		kind, ok := fixKinds[fix.Kind]
		if !ok || fix.Start < 0 || fix.End <= fix.Start || fix.End > len(fix.Sentence) {
			return nil, fmt.Errorf("read %s, line %d: bad fix", path, line)
		}
		for range fixTimes {
			out = append(out, names.Marked{Text: fix.Sentence, Names: []names.Mark{{Start: fix.Start, End: fix.End, Kind: kind, Sure: 1}}, Only: true})
		}
	}
	return out, nil
}

func readMarked(path string) ([]names.Marked, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(path, ".jsonl") {
		return readFixes(path, data)
	}
	var rows [][2]json.RawMessage
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	out := make([]names.Marked, 0, len(rows))
	for i, row := range rows {
		var m names.Marked
		var marks [][4]any
		if err := json.Unmarshal(row[0], &m.Text); err != nil {
			return nil, fmt.Errorf("read %s, row %d: %w", path, i+1, err)
		}
		if err := json.Unmarshal(row[1], &marks); err != nil {
			return nil, fmt.Errorf("read %s, row %d: %w", path, i+1, err)
		}
		var starts []int
		for at := range m.Text {
			starts = append(starts, at)
		}
		starts = append(starts, len(m.Text))
		for _, mark := range marks {
			start, ok1 := mark[0].(float64)
			end, ok2 := mark[1].(float64)
			label, ok3 := mark[2].(string)
			sure, ok4 := mark[3].(float64)
			kind, ok5 := labels[label]
			if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || start < 0 || end <= start || int(end) >= len(starts) {
				return nil, fmt.Errorf("read %s, row %d: bad mark %v", path, i+1, mark)
			}
			m.Names = append(m.Names, names.Mark{Start: starts[int(start)], End: starts[int(end)], Kind: kind, Sure: float32(sure)})
		}
		out = append(out, m)
	}
	return out, nil
}

func train(args []string) error {
	flags := flag.NewFlagSet("train", flag.ContinueOnError)
	out := flags.String("out", "", "file to write")
	rounds := flags.Int("rounds", 4, "times to go through the examples")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *out == "" || flags.NArg() == 0 || *rounds < 1 {
		return fmt.Errorf("give -out and at least one file of marked sentences")
	}
	random := rand.New(rand.NewPCG(1, 2026))
	var all []names.Marked
	for _, path := range flags.Args() {
		marked, err := readMarked(path)
		if err != nil {
			return err
		}
		all = append(all, marked...)
	}
	random.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
	held := all[:len(all)/20]
	all = all[len(all)/20:]
	began := time.Now()
	net := names.New(names.Count(all), random)
	examples := net.Examples(all)
	fmt.Printf("%d sentences, %d mentions\n", len(all), len(examples))
	net.Train(examples, *rounds, random)
	right, name, checks := net.Check(net.Examples(held))
	fmt.Printf("trained in %s; on %d mentions held back, %.1f%% exactly right and %.1f%% right about being a name\n",
		time.Since(began).Round(time.Second), checks, 100*right, 100*name)
	file, err := os.Create(*out)
	if err != nil {
		return err
	}
	if err := net.Write(file); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func readNet(path string) (*names.Net, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	return names.Read(file)
}

// check measures a net on marked sentences it was not trained on.
func check(args []string) error {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	path := flags.String("net", "internal/names/net.bin.gz", "trained net")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() == 0 {
		return fmt.Errorf("give at least one file of marked sentences")
	}
	net, err := readNet(*path)
	if err != nil {
		return err
	}
	for _, file := range flags.Args() {
		marked, err := readMarked(file)
		if err != nil {
			return err
		}
		right, name, checks := net.Check(net.Examples(marked))
		fmt.Printf("%s: %d mentions, %.1f%% exactly right and %.1f%% right about being a name\n", file, checks, 100*right, 100*name)
	}
	return nil
}

type story struct{ Source, Title, Body string }

// list prints every possible name with each kind's chance as JSON lines.
func list(args []string) error {
	flags := flag.NewFlagSet("list", flag.ContinueOnError)
	path := flags.String("net", "internal/names/net.bin.gz", "trained net")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return fmt.Errorf("give one file of stories")
	}
	net, err := readNet(*path)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(flags.Arg(0))
	if err != nil {
		return err
	}
	var stories []story
	if err := json.Unmarshal(data, &stories); err != nil {
		return err
	}
	encoder := json.NewEncoder(os.Stdout)
	for i, s := range stories {
		text := names.StoryText(s.Title, s.Body)
		for _, m := range names.Find(text, net.Commonness) {
			row := map[string]any{"story": i, "source": s.Source, "name": m.Name, "chances": net.Judge(m),
				"near": text[max(0, m.Start-50):m.Start] + "[" + text[m.Start:m.End] + "]" + text[m.End:min(len(text), m.End+40)]}
			if err := encoder.Encode(row); err != nil {
				return err
			}
		}
	}
	return nil
}
