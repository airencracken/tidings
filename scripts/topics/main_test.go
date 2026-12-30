// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/airencracken/tidings/internal/topics"
)

func write(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTrainAndSave(t *testing.T) {
	t.Parallel()
	sports, food := slices.Index(topics.Names, "Sports"), slices.Index(topics.Names, "Food & Drink")
	var stories []story
	var marks, exam strings.Builder
	for i := range 60 {
		s, at := story{"goalkeeper saves penalty again", "striker scored during league match", fmt.Sprint(i % 9)}, sports
		if i%2 == 1 {
			s, at = story{"sourdough bread recipe tonight", "bake flour butter oven kitchen", fmt.Sprint(i % 9)}, food
		}
		stories = append(stories, s)
		chances := make([]float32, len(topics.Names))
		chances[at] = 1
		row, _ := json.Marshal([]any{i, chances})
		marks.Write(append(row, '\n'))
		if i < 6 {
			row, _ = json.Marshal([]any{i, []string{topics.Names[at]}})
			exam.Write(append(row, '\n'))
		}
	}
	marks.WriteString(`[61,[0.1,`) // cut off
	data, _ := json.Marshal(stories)
	base := []string{"-stories", write(t, "s", string(data)), "-marks", write(t, "m", marks.String()), "-test", write(t, "e", exam.String()), "-rounds", "15"}
	made := filepath.Join(t.TempDir(), "net")
	var out bytes.Buffer
	fixes := write(t, "f", `{"title":"velodrome keirin sprint","body":"velodrome keirin","topics":["Cars & Bikes"]}`+"\n"+`{"title":"zzz","body":"","topics":[]}`)
	if err := run(append(slices.Clone(base), "-write", made, fixes), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "74 stories") || !strings.Contains(out.String(), "net      at 0.5: 6 stories, 100% get a topic, first right 100%") {
		t.Error(out.String())
	}
	if info, err := os.Stat(made); err != nil || info.Size() == 0 {
		t.Error(info, err)
	}
	for name, args := range map[string][]string{
		"an unknown topic": append(slices.Clone(base), write(t, "f", `{"title":"a","topics":["Nonsense"]}`)),
		"a broken fix":     append(slices.Clone(base), write(t, "f", `{"title":`)),
		"a missing file":   append(slices.Clone(base), "/nonexistent"),
		"broken vectors":   append(slices.Clone(base), "-vectors", write(t, "v", "word one two")),
		"an empty vector":  append(slices.Clone(base), "-vectors", write(t, "v", "word")),
		"no such story":    append(slices.Clone(base), "-test", write(t, "e", `[900,["AI"]]`)),
		"broken stories":   {"-stories", write(t, "s", "{")},
	} {
		if err := run(args, &bytes.Buffer{}); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
}
