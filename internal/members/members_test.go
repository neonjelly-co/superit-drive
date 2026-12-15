package members

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	l, err := Parse([]byte(`{"schemaVersion":1,"members":[
		{"userId":"u1","email":"reka@example.com","displayName":"Réka Kovács","sessionVersion":1,"role":"admin","extra":true},
		{"userId":"u2","email":"bence@example.com","displayName":"Bence Tóth","sessionVersion":1,"role":"member"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := l.Lookup("u1"); !ok || m.Role != RoleAdmin || m.DisplayName != "Réka Kovács" {
		t.Fatalf("u1: %+v %v", m, ok)
	}
	if _, ok := l.Lookup("u3"); ok {
		t.Fatal("u3 is not a member")
	}
}

// An address belongs to a member however its case is written, and only exactly: dots and "+" tags make other addresses.
func TestByEmail(t *testing.T) {
	l, err := Parse([]byte(`{"schemaVersion":1,"members":[
		{"userId":"u1","email":"Reka.Kovacs@Example.com","displayName":"Zoe","sessionVersion":1,"role":"admin"},
		{"userId":"u2","email":"bence+drive@example.com","displayName":"Zoe","sessionVersion":1,"role":"member"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for address, want := range map[string]string{
		"reka.kovacs@example.com":   "u1",
		" REKA.KOVACS@EXAMPLE.COM ": "u1",
		"rekakovacs@example.com":    "",
		"reka.kovacs+x@example.com": "",
		"bence+drive@example.com":   "u2",
		"bence@example.com":         "",
		"":                          "",
	} {
		m, ok := l.ByEmail(address)
		if ok != (want != "") || m.UserID != want {
			t.Errorf("%q: got %q %v, want %q", address, m.UserID, ok, want)
		}
	}
}

// These examples exercise the same file format in the daemon, gateway and Drive.
func TestDirectoryContract(t *testing.T) {
	data, err := os.ReadFile("testdata/directory.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name      string
		Valid     bool
		Directory json.RawMessage
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			if _, err := Parse(tc.Directory); (err == nil) != tc.Valid {
				t.Errorf("valid = %v, got error %v", tc.Valid, err)
			}
		})
	}
}

func TestWatchPicksUpANewVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "members.json")
	write := func(data string) {
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"schemaVersion":1,"members":[{"userId":"u1","email":"a@example.com","displayName":"Zoe","sessionVersion":1,"role":"member"}]}`)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w, err := Watch(ctx, path, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := w.Current().Lookup("u2"); ok {
		t.Fatal("u2 should not be a member yet")
	}

	write(`{"schemaVersion":1,"members":[{"userId":"u2","email":"b@example.com","displayName":"Zoe","sessionVersion":1,"role":"member"}]}`)
	waitFor(t, func() bool { _, ok := w.Current().Lookup("u2"); return ok })
	if _, ok := w.Current().Lookup("u1"); ok {
		t.Fatal("u1 was removed")
	}

	// A broken version keeps the previous list.
	write(`{"schemaVersion":2,"members":[]}`)
	time.Sleep(2 * PollInterval)
	if _, ok := w.Current().Lookup("u2"); !ok {
		t.Fatal("a broken file must not drop the previous list")
	}
}

func TestWatchNeedsAReadableFileAtStart(t *testing.T) {
	_, err := Watch(context.Background(), filepath.Join(t.TempDir(), "missing.json"), slog.Default())
	if err == nil || !strings.Contains(err.Error(), "missing.json") {
		t.Fatalf("expected an error naming the file, got %v", err)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * PollInterval)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestAllListsEveryMemberByName(t *testing.T) {
	l, err := Parse([]byte(`{"schemaVersion":1,"members":[
		{"userId":"u3","email":"zoe@example.com","displayName":"Zoe","sessionVersion":1,"role":"member"},
		{"userId":"u1","email":"reka@example.com","displayName":"Réka Kovács","sessionVersion":1,"role":"admin"},
		{"userId":"u2","email":"bence@example.com","displayName":"bence Tóth","sessionVersion":1,"role":"member"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range l.All() {
		got = append(got, m.UserID)
	}
	if want := []string{"u2", "u1", "u3"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// A version that cannot be read stays refused for as long as the file stays as it is, so that the log can say so
// again: read once and then taken for fine, a list nobody can read would be one line in the log.
func TestABrokenVersionStaysAProblemUntilItChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "members.json")
	good := `{"schemaVersion":1,"members":[{"userId":"u1","email":"a@example.com","displayName":"Zoe","sessionVersion":1,"role":"member"}]}`
	if err := os.WriteFile(path, []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	w := &Watcher{path: path, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := w.reload(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schemaVersion":1,"members": [`), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if err := w.reload(); err == nil {
			t.Fatalf("read %d of a broken version: no problem", i+1)
		}
	}
	if _, ok := w.Current().Lookup("u1"); !ok {
		t.Fatal("the list before the broken version is gone")
	}
	if err := os.WriteFile(path, []byte(good+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := w.reload(); err != nil {
		t.Fatalf("a version that reads again: %v", err)
	}
}

// A display name is shown to people outside the project too: it is kept as one line, without the characters that
// turn the direction of text, and no longer than a name is.
func TestADisplayNameIsOneLineOfPlainText(t *testing.T) {
	l, err := Parse([]byte(`{"schemaVersion":1,"members":[
		{"userId":"u1","email":"a@example.com","sessionVersion":1,"role":"member","displayName":"Anna‮ gnp.exe\r\nBcc: x"},
		{"userId":"u2","email":"b@example.com","sessionVersion":1,"role":"member","displayName":"` + strings.Repeat("n", 500) + `"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := l.Lookup("u1"); m.DisplayName != "Anna gnp.exe Bcc: x" {
		t.Errorf("a name with a direction override and a line break: %q", m.DisplayName)
	}
	if m, _ := l.Lookup("u2"); len([]rune(m.DisplayName)) != MaxDisplayName {
		t.Errorf("a name of 500 characters is kept as %d", len([]rune(m.DisplayName)))
	}
}
