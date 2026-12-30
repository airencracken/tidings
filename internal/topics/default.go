// SPDX-License-Identifier: AGPL-3.0-or-later

package topics

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
	"sync"
)

//go:embed net.bin.gz
var trained []byte

// Default is the net that comes with Tidings, loaded on first use.
var Default = sync.OnceValues(func() (*Net, error) {
	small, err := gzip.NewReader(bytes.NewReader(trained))
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(small, 1<<24))
	if err != nil {
		return nil, err
	}
	return Unpack(data)
})
