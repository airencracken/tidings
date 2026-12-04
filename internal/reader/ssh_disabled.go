//go:build no_ssh

// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"errors"
	"net"
)

type sshListener interface {
	Serve(net.Listener) error
	Close() error
}

func (*App) SSHServer(keysFile, hostKey string) (sshListener, error) {
	return nil, errors.New("SSH support is disabled in this build")
}
