//go:build no_ssh

// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import "testing"

func TestSSHDisabledBuild(t *testing.T) {
	t.Parallel()
	var app *App
	listener, err := app.SSHServer("", "")
	if listener != nil || err == nil {
		t.Fatal("an SSH listener was available with SSH support disabled")
	}
}
