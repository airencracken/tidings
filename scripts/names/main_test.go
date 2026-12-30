// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/airencracken/tidings/internal/names"
)

func TestReadFixes(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "fixes.jsonl")
	write := func(s string) {
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"name":"Claude","kind":"thing","sentence":"Ask Claude today","start":4,"end":10}
{"name":"ICE","kind":"same","same_as":"Immigration","sentence":"ICE said","start":0,"end":3}

`)
	got, err := readMarked(path)
	if err != nil || len(got) != fixTimes || !got[0].Only || got[0].Names[0] != (names.Mark{Start: 4, End: 10, Kind: names.Thing, Sure: 1}) {
		t.Fatalf("%v %+v", err, got)
	}
	for _, bad := range []string{`{`, `{"kind":"animal","sentence":"abc","start":0,"end":1}`, `{"kind":"thing","sentence":"abc","start":0,"end":9}`, `{"kind":"thing","sentence":"abc","start":2,"end":2}`, `{"kind":"thing","sentence":"abc","start":-1,"end":2}`} {
		write(bad)
		if _, err := readMarked(path); err == nil {
			t.Errorf("read %s", bad)
		}
	}
}
