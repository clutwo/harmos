package pleasant

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	gokeepasslib "github.com/tobischo/gokeepasslib/v3"

	"github.com/pottom/harmos/internal/secret"
)

func TestSyncProducesOpenableCache(t *testing.T) {
	srv := fakeServer(t, true)
	c := loggedInClient(t, srv)
	cachePath := filepath.Join(t.TempDir(), "sub", "work.kdbx") // dir is created

	const master = "master-pw"
	res, err := Sync(t.Context(), c, srv.URL, SyncOptions{
		Comment:   "harmos test sync",
		CachePath: cachePath,
		Master:    secret.New(master),
		Now:       time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Entries != 7 || res.Attachments != 3 {
		t.Fatalf("stats: entries=%d attachments=%d", res.Entries, res.Attachments)
	}

	info, err := os.Stat(cachePath)
	if err != nil {
		t.Fatalf("cache not written: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("cache perms = %#o, want 0600", info.Mode().Perm())
	}

	// the cache decrypts with the master and holds the expected entries
	f, err := os.Open(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	db := gokeepasslib.NewDatabase()
	db.Credentials = gokeepasslib.NewPasswordCredentials(master)
	if err := gokeepasslib.NewDecoder(f).Decode(db); err != nil {
		t.Fatalf("decode cache: %v", err)
	}
	if err := db.UnlockProtectedEntries(); err != nil {
		t.Fatal(err)
	}
	if got := len(allEntries(db)); got != 7 {
		t.Errorf("cache has %d entries, want 7", got)
	}

	// no temp files left behind in the cache dir
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(cachePath), ".harmos-*"))
	if len(leftovers) != 0 {
		t.Errorf("temp files left behind: %v", leftovers)
	}
}

func TestSyncFallsBackToOnlineCache(t *testing.T) {
	srv := fakeServer(t, false)
	c := loggedInClient(t, srv)
	cachePath := filepath.Join(t.TempDir(), "work.kdbx")

	res, err := Sync(t.Context(), c, srv.URL, SyncOptions{
		CachePath: cachePath, Master: secret.New("m"), Now: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Online || res.Entries != 7 || res.Attachments != 0 {
		t.Fatalf("online=%v entries=%d attachments=%d", res.Online, res.Entries, res.Attachments)
	}

	f, err := os.Open(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	db := gokeepasslib.NewDatabase()
	db.Credentials = gokeepasslib.NewPasswordCredentials("m")
	if err := gokeepasslib.NewDecoder(f).Decode(db); err != nil {
		t.Fatal(err)
	}
	if err := db.UnlockProtectedEntries(); err != nil {
		t.Fatal(err)
	}
	mode := ""
	for _, cd := range db.Content.Meta.CustomData {
		if cd.Key == MetaMode {
			mode = cd.Value
		}
	}
	if mode != "online" {
		t.Errorf("%s = %q, want online", MetaMode, mode)
	}
	for _, e := range allEntries(db) {
		if e.GetPassword() != "" {
			t.Fatalf("online cache holds a password for %q", e.GetTitle())
		}
		id := e.GetContent(fieldServerID)
		pw, err := c.Password(t.Context(), id)
		if err != nil {
			t.Fatalf("password for %s: %v", id, err)
		}
		_ = pw // fetched on demand; the cache never holds it
	}
}

func TestSyncRefusesExpiredPackage(t *testing.T) {
	srv := fakeServer(t, true)
	c := loggedInClient(t, srv)
	cachePath := filepath.Join(t.TempDir(), "work.kdbx")

	// Now past the package's 9999 Expiry so it reads as expired.
	future := time.Date(10001, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := Sync(t.Context(), c, srv.URL, SyncOptions{
		CachePath: cachePath, Master: secret.New("m"), Now: future,
	}); err == nil {
		t.Fatal("expected sync to refuse an expired package")
	}
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Error("no cache should be written for an expired package")
	}
}
