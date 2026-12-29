//go:build !no_ssh

// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"crypto/ed25519"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestWishSSHAuthenticatesAndNavigates(t *testing.T) {
	t.Parallel()
	store := testStore(t)
	testSource(t, store, 2, "alice-private-feed", false)
	testSource(t, store, 3, "bob-private-feed", false)
	app := &App{Store: store}
	_, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "keys")
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	if err := os.WriteFile(keyFile, []byte("alice "+key+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	server, err := app.SSHServer(keyFile, filepath.Join(dir, "host-key"))
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close(); <-finished })
	dial := func(name string) (*ssh.Client, error) {
		return ssh.Dial("tcp", listener.Addr().String(), &ssh.ClientConfig{
			User: name, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
			HostKeyCallback: ssh.FixedHostKey(server.HostSigners[0].PublicKey()), Timeout: 3 * time.Second,
		})
	}
	if denied, err := dial("bob"); err == nil {
		denied.Close()
		t.Fatal("key worked for the wrong account")
	}
	client, err := dial("alice")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	command, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := command.Output("echo unauthorized"); err == nil || len(out) != 0 {
		t.Fatal("SSH accepted a shell command")
	}
	command.Close()
	snapshot := func() (string, error) {
		t.Helper()
		channel, err := client.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		defer channel.Close()
		output, err := channel.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := channel.Shell(); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(output)
		if err != nil {
			t.Fatal(err)
		}
		return string(data), channel.Wait()
	}
	if text, err := snapshot(); err != nil || !strings.Contains(text, "alice-private-feed") || strings.Contains(text, "bob-private-feed") || strings.ContainsAny(text, "\x1b\r") {
		t.Fatal("unexpected non-interactive snapshot", err, text)
	}

	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if err := session.RequestPty("xterm-256color", 22, 105, ssh.TerminalModes{}); err != nil {
		t.Fatal(err)
	}
	input, err := session.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := session.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Shell(); err != nil {
		t.Fatal(err)
	}
	awaitWishOutput(t, output, "alice-private-feed")
	if err := session.WindowChange(13, 64); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(input, "\r"); err != nil {
		t.Fatal(err)
	}
	awaitWishOutput(t, output, "alice-private-feed")
	if err := os.WriteFile(keyFile, []byte("# account key revoked\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(input, "r"); err != nil {
		t.Fatal(err)
	}
	if text, err := snapshot(); err == nil || text != "" {
		t.Fatal("revoked key read snapshot over existing connection")
	}
	closed := make(chan error, 1)
	go func() { closed <- session.Wait() }()
	// A key pressed while the story is still loading is ignored, so press again
	// until the session has read one. The regular check, every ten seconds,
	// comes too late to pass this.
	deadline, again := time.After(5*time.Second), time.NewTicker(50*time.Millisecond)
	defer again.Stop()
	for open := true; open; {
		select {
		case err := <-closed:
			if err != nil {
				t.Fatal(err)
			}
			open = false
		case <-again.C:
			// This fails once the session has closed.
			_, _ = io.WriteString(input, "r")
		case <-deadline:
			t.Fatal("an open session continued after key revocation")
		}
	}
	if reconnect, err := dial("alice"); err == nil {
		reconnect.Close()
		t.Fatal("revoked key could reconnect")
	}
}

func awaitWishOutput(t *testing.T, output io.Reader, want string) {
	t.Helper()
	found := make(chan bool, 1)
	go func() {
		buffer := make([]byte, 4096)
		previous := ""
		for {
			n, err := output.Read(buffer)
			text := previous + string(buffer[:n])
			if strings.Contains(text, want) {
				found <- true
				return
			}
			if err != nil {
				found <- false
				return
			}
			previous = text[max(0, len(text)-len(want)):]
		}
	}()
	select {
	case ok := <-found:
		if !ok {
			t.Fatalf("terminal ended before displaying %q", want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("terminal did not display %q", want)
	}
}

func TestWishControlSequencesAndKeyFileValidation(t *testing.T) {
	t.Parallel()
	if actual := wishText("Read\x1b]52;c;secret\a\u202e this\nnow", true); actual != "Read this\nnow" {
		t.Fatalf("terminal text = %q", actual)
	}
	_, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	path := filepath.Join(t.TempDir(), "keys")
	for _, row := range []string{"../owner " + key, "alice command=\"x\" " + key, "alice " + key + "\nbob " + key} {
		if err := os.WriteFile(path, []byte(row+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := wishKeys(path); err == nil {
			t.Fatal("malformed key mapping accepted")
		}
	}
}

func TestWishReaderSharesSavedStateAndFeedPrivacy(t *testing.T) {
	t.Parallel()
	store := testStore(t)
	alice := testSource(t, store, 2, "alice-only-feed", false)
	bob := testSource(t, store, 3, "bob-only-feed", false)
	app := &App{Store: store}
	model := wishModel{app: app, ctx: t.Context(), width: 100, height: 24, account: func() (User, error) { return app.wishAccount(t.Context(), "alice") }}
	result := model.load("", false, false)().(wishResult)
	if result.err != nil || len(result.entries) != 1 || result.entries[0].FeedID != alice.ID {
		t.Fatalf("unexpected visible stories: %v", result.err)
	}
	model.storyID = entryID(t, store, bob)
	if result := model.load("", false, false)().(wishResult); result.err == nil {
		t.Fatal("another account's story was visible")
	}
	model.storyID = entryID(t, store, alice)
	if result := model.load("", false, true)().(wishResult); result.err != nil {
		t.Fatal(result.err)
	}
	var count int
	if err := store.DB.QueryRow("SELECT count(*) FROM story_visits WHERE user_id=2 AND entry_id=?", model.storyID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("SSH openings did not inform the shared interest shelf: %d %v", count, err)
	}
	if result := model.load("saved", true, false)().(wishResult); result.err != nil || !result.story.Saved {
		t.Fatal("SSH save did not update the reading state")
	}
	if list := entries(t, store, 2, "saved"); len(list) != 1 || list[0].ID != model.storyID {
		t.Fatal("web queries did not see the SSH edit")
	}
}

func TestWishRejectsPendingAccount(t *testing.T) {
	t.Parallel()
	h := joinHarness(t)
	pendingAccount(t, h.store, "waiting1")
	app := h.app
	if _, err := app.wishAccount(t.Context(), "waiting1"); err == nil {
		t.Fatal("a pending account opened the SSH reader")
	}
}
