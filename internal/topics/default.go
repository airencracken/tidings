// SPDX-License-Identifier: AGPL-3.0-or-later

package topics

import (
	"bytes"
	_ "embed"
	"sync"

	"github.com/airencracken/comfylib/smallnet"
)

//go:embed net.bin.gz
var trained []byte

// Default is the net that comes with Tidings, loaded on first use.
var Default = sync.OnceValues(func() (*Net, error) {
	data, err := smallnet.Inflate(bytes.NewReader(trained), 1<<24)
	if err != nil {
		return nil, err
	}
	return Unpack(data)
})
