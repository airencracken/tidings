// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/airencracken/tidings/internal/meaning"
)

// trainedTable is a table as training writes it: 2 words, no pairs, 1 piece.
func trainedTable() []byte {
	var out []byte
	for _, n := range []uint32{2, 0, 1, meaning.Size} {
		out = binary.LittleEndian.AppendUint32(out, n)
	}
	for range meaning.Size {
		out = binary.LittleEndian.AppendUint32(out, 0)
	}
	for range 3 {
		out = binary.LittleEndian.AppendUint32(out, math.Float32bits(0.01))
	}
	for i := range 3 * meaning.Size {
		out = append(out, byte(i%250))
	}
	return out
}

func TestPackWritesANetTidingsReads(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	from, to := filepath.Join(dir, "in"), filepath.Join(dir, "out")
	if err := os.WriteFile(from, trainedTable(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(from, to); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(to)
	if err != nil {
		t.Fatal(err)
	}
	n, err := meaning.Read(data)
	if err != nil || !n.Sense("boats", "").Known() {
		t.Fatal("the net can't be used", err)
	}
}

func TestPackRefusesDamagedTables(t *testing.T) {
	t.Parallel()
	good := trainedTable()
	wide := append([]byte(nil), good...)
	wide[12] = 7
	big := append([]byte(nil), good...)
	big[3] = 0xff
	for name, data := range map[string][]byte{"empty": nil, "cut": good[:len(good)-1], "longer": append(append([]byte(nil), good...), 1), "wrong width": wide, "too big": big} {
		if _, err := pack(data); err == nil {
			t.Errorf("packed a table that is %s", name)
		}
	}
	if err := run(filepath.Join(t.TempDir(), "missing"), "nowhere"); err == nil {
		t.Error("read a missing file")
	}
}
