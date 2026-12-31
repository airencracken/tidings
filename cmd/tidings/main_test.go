package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/airencracken/comfylib/svcconfig"
	"github.com/airencracken/tidings/internal/reader"
)

func TestPasswordFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "password")
	if err := os.WriteFile(file, []byte("a quiet morning with books\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readPassword(file)
	if err != nil || got != "a quiet morning with books" {
		t.Fatalf("read password %q %v", got, err)
	}
	if err = os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = readPassword(file); err == nil {
		t.Fatal("public password file accepted")
	}
	if _, err = readPassword(dir); err == nil {
		t.Fatal("directory accepted as password file")
	}
	if err = os.WriteFile(file, []byte(strings.Repeat("x", 1025)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = readPassword(file); err == nil {
		t.Fatal("oversized file accepted")
	}
}
func TestCommandsAndConfiguration(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TIDINGS_DATA_DIR", filepath.Join(dir, "data"))
	t.Setenv("TIDINGS_BASE_URL", "")
	t.Setenv("TIDINGS_SECURE_COOKIES", "")
	args := os.Args
	t.Cleanup(func() { os.Args = args })
	password := filepath.Join(dir, "password")
	if err := os.WriteFile(password, []byte("quiet mornings and books"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"create-owner", "set-password"} {
		os.Args = []string{"tidings", command, "--username", "host", "--password-file", password}
		if err := run(); err != nil {
			t.Fatal(err)
		}
	}
	os.Args = []string{"tidings", "serve"}
	t.Setenv("TIDINGS_ADDR", "0.0.0.0:8085")
	if err := run(); err == nil || !strings.Contains(err.Error(), "beyond loopback") {
		t.Fatalf("unsafe bind accepted %v", err)
	}
	t.Setenv("TIDINGS_BASE_URL", "https://example.org/path")
	if err := run(); err == nil {
		t.Fatal("base URL with path accepted")
	}
	os.Args = []string{"tidings", "unknown"}
	if err := run(); err == nil {
		t.Fatal("unknown command accepted")
	}
}

// The bad proxy list stops the server just after the checks under test.
func TestHomeHTTPLetsTidingsListen(t *testing.T) {
	args := os.Args
	t.Cleanup(func() { os.Args = args })
	os.Args = []string{"tidings", "serve"}
	t.Setenv("TIDINGS_ADDR", "0.0.0.0:8085")
	t.Setenv("TIDINGS_SECURE_COOKIES", "")
	t.Setenv("TIDINGS_TRUSTED_PROXIES", "stop here")
	for _, test := range []struct{ home, base, says string }{
		{"", "http://192.168.1.20:8085", "TIDINGS_BASE_URL"},
		{"false", "http://192.168.1.20:8085", "TIDINGS_BASE_URL"},
		{"yes", "http://192.168.1.20:8085", "TIDINGS_HOME_HTTP must be true or false"},
		{"nas.local", "http://nas.local:8085", "stop here"},
		{"true", "", "beyond loopback"},
		{"true", "http://nas.local:8085", "TIDINGS_BASE_URL"},
		{"true", "http://192.168.1.20:8085", "stop here"},
	} {
		t.Setenv("TIDINGS_DATA_DIR", filepath.Join(t.TempDir(), "data"))
		t.Setenv("TIDINGS_HOME_HTTP", test.home)
		t.Setenv("TIDINGS_BASE_URL", test.base)
		if err := run(); err == nil || !strings.Contains(err.Error(), test.says) {
			t.Errorf("%+v: %v", test, err)
		}
	}
}

func TestBackupRestoreAndProxyCommands(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TIDINGS_DATA_DIR", filepath.Join(dir, "data"))
	t.Setenv("TIDINGS_BACKUP_INTERVAL", "0")
	args := os.Args
	t.Cleanup(func() { os.Args = args })
	s, err := reader.OpenStore(os.Getenv("TIDINGS_DATA_DIR"))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CreateOwner(context.Background(), "host", "quiet mornings and books"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	destination := filepath.Join(dir, "copies")
	os.Args = []string{"tidings", "backup", "--destination", destination}
	if err = run(); err != nil {
		t.Fatal(err)
	}
	copies, err := os.ReadDir(destination)
	if err != nil || len(copies) != 1 {
		t.Fatal(copies, err)
	}
	restored := filepath.Join(dir, "restored")
	os.Args = []string{"tidings", "restore", "--archive", filepath.Join(destination, copies[0].Name()), "--destination", restored}
	if err = run(); err != nil {
		t.Fatal(err)
	}
	s, err = reader.OpenStore(restored)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Login(context.Background(), "host", "quiet mornings and books"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	t.Setenv("TIDINGS_DATA_DIR", filepath.Join(dir, "never-created"))
	for _, proxy := range []string{"caddy", "nginx", "apache"} {
		os.Args = []string{"tidings", "proxy-config", proxy, "--domain", "reader.example.net"}
		if err = run(); err != nil {
			t.Fatal(proxy, err)
		}
	}
	if _, err = os.Stat(os.Getenv("TIDINGS_DATA_DIR")); !os.IsNotExist(err) {
		t.Fatal("proxy config opened the database", err)
	}
}

func TestHelpListsEveryCommandAndSetting(t *testing.T) {
	for _, name := range append([]string{"TIDINGS_DATA_DIR", "tidings serve", "tidings setup", "tidings create-owner", "tidings set-password", "tidings backup", "tidings restore", "tidings upgrade-database", "tidings proxy-config", "tidings --version"}, serviceSettings...) {
		if !strings.Contains(helpText, name) {
			t.Errorf("help does not mention %s", name)
		}
	}
	for _, line := range strings.Split(helpText, "\n") {
		if len(line) > 100 {
			t.Errorf("help line is too long for a terminal: %q", line)
		}
	}
}

func TestInterestProvidersReachService(t *testing.T) {
	values := map[string]string{
		"TIDINGS_SEARXNG_URL":     "http://127.0.0.1:8080/search",
		"TIDINGS_SEARXNG_ENGINES": "google,bing,duckduckgo",
		"TIDINGS_BRAVE_API_KEY":   "example-brave-key",
		"TIDINGS_KAGI_API_KEY":    "example-kagi-key",
	}
	for name, value := range values {
		t.Setenv(name, value)
	}
	settings, err := processSettings(svcconfig.Paths{})
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range values {
		if settings[name] != value {
			t.Errorf("%s was not passed to the service", name)
		}
	}
}

// set-password is how an owner recovers an account, so it revokes the
// member's working share links along with the new password.
func TestSetPasswordRevokesShareLinks(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	t.Setenv("TIDINGS_DATA_DIR", data)
	args := os.Args
	t.Cleanup(func() { os.Args = args })
	s, err := reader.OpenStore(data)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CreateOwner(context.Background(), "host", "quiet mornings and books"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec(`INSERT INTO feeds(id,url,title) VALUES(1,'https://example.org/f','F');
INSERT INTO entries(id,feed_id,key,title,url,body,published) VALUES(1,1,'k','T','https://example.org/s','',1);
INSERT INTO share_links(entry_id,user_id,prefix,digest,created_at,expires_at) SELECT 1,id,'abcdefghijkl','` + strings.Repeat("a", 64) + `',1,4102444800 FROM users`); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	password := filepath.Join(dir, "password")
	if err = os.WriteFile(password, []byte("a brand new quiet morning"), 0600); err != nil {
		t.Fatal(err)
	}
	os.Args = []string{"tidings", "set-password", "--username", "host", "--password-file", password}
	if err = run(); err != nil {
		t.Fatal(err)
	}
	s, err = reader.OpenStore(data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	var working int
	if err = s.DB.QueryRow("SELECT count(*) FROM share_links WHERE revoked_at IS NULL").Scan(&working); err != nil || working != 0 {
		t.Fatalf("set-password left %d working share links: %v", working, err)
	}
}
