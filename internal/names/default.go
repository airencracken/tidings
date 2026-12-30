// SPDX-License-Identifier: AGPL-3.0-or-later

package names

import (
	"bytes"
	_ "embed"
	"sync"
)

//go:embed net.bin.gz
var trained []byte

// Default is the net that comes with Tidings, loaded on first use.
var Default = sync.OnceValues(func() (*Net, error) { return Read(bytes.NewReader(trained)) })
