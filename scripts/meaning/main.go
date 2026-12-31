// SPDX-License-Identifier: AGPL-3.0-or-later

// Command meaning turns a trained table into the net file Tidings reads:
//
//	go run ./scripts/meaning trained.bin internal/meaning/net.bin
//
// The trained table is four little-endian uint32 (rows for words, pairs and
// pieces, and the width), the middle and a scale for each row as float32, and
// then one signed byte a value.
package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"

	"github.com/airencracken/comfylib/smallnet"

	"github.com/airencracken/tidings/internal/meaning"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: meaning trained.bin net.bin")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "meaning:", err)
		os.Exit(1)
	}
}

func run(from, to string) error {
	data, err := os.ReadFile(from) //nolint:gosec // The person training a net names the file.
	if err != nil {
		return err
	}
	packed, err := pack(data)
	if err != nil {
		return err
	}
	return os.WriteFile(to, packed, 0o644) //nolint:gosec // It is part of the source.
}

func pack(data []byte) ([]byte, error) {
	r := smallnet.NewReader(data, "")
	out := []byte(meaning.Header)
	rows := 0
	for range 3 {
		n := r.Uint32()
		if n > 1<<20 {
			return nil, errors.New("wrong number of rows")
		}
		rows += int(n)
		out = binary.LittleEndian.AppendUint32(out, n)
	}
	if r.Uint32() != meaning.Size {
		return nil, errors.New("wrong width")
	}
	out = smallnet.AppendFloats(out, r.Floats(meaning.Size))
	scales, table := r.Floats(rows), r.Bytes(rows*meaning.Size)
	if err := r.Finish(); err != nil {
		return nil, err
	}
	values := make([]float32, len(table))
	for i, v := range table {
		values[i] = scales[i/meaning.Size] * float32(int8(v)) //nolint:gosec // The byte is a signed one.
	}
	out = smallnet.AppendTable(out, values, meaning.Size)
	if _, err := meaning.Read(out); err != nil {
		return nil, err
	}
	return out, nil
}
