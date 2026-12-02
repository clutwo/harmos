package session

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	gokeyring "github.com/zalando/go-keyring"

	"github.com/pottom/harmos/internal/config"
	"github.com/pottom/harmos/internal/keyring"
	"github.com/pottom/harmos/internal/secret"
	"github.com/pottom/harmos/internal/source/pleasant"
	"github.com/pottom/harmos/internal/vault"
)

// An online cache holds no password; the reader marks its entries with the
// server id, and Password fetches it with the saved web session.
func TestOnlineCachePasswordComesFromServer(t *testing.T) {
	gokeyring.MockInit()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "s=ok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v6/rest/IsOfflineAvailable":
			_, _ = w.Write([]byte("true"))
		case "/api/v6/rest/credentials/e1/password":
			_, _ = w.Write([]byte(`"hunter2"`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("HARMOS_BROWSER", "/nonexistent") // the saved session must be enough

	dir := t.TempDir()
	cache := filepath.Join(dir, "work.kdbx")
	res, err := pleasant.MapTree(pleasant.Folder{
		Id: "root", Name: "Root", HasViewEntryContentsAccess: true,
		Credentials: []pleasant.Credential{{Id: "e1", Name: "db", Username: "admin"}},
	}, pleasant.Meta{SourceURL: srv.URL, FetchedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := pleasant.Write(res.DB, cache, secret.New("m"), ""); err != nil {
		t.Fatal(err)
	}
	v, err := vault.Open(cache, "work", vault.Credentials{Password: secret.New("m")})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Entries) != 1 || v.Entries[0].RemoteID != "e1" || !v.Entries[0].Password.IsZero() {
		t.Fatalf("entries = %+v", v.Entries)
	}

	cfgPath := filepath.Join(dir, "config.toml")
	if _, err := config.WritePleasantSource(cfgPath, "work", srv.URL, "", cache, "", config.AuthBrowser, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := keyring.StoreSession("work", secret.New("s=ok")); err != nil {
		t.Fatal(err)
	}
	pw, err := Password(t.Context(), cfg, v.Entries[0], func() { t.Fatal("browser should not open") })
	if err != nil || pw.Reveal() != "hunter2" {
		t.Fatalf("Password = %v, %v", pw, err)
	}

	// An entry from a normal cache never goes to the server.
	local := vault.Entry{Source: "nope", Password: secret.New("x")}
	if pw, err := Password(t.Context(), cfg, local, nil); err != nil || pw.Reveal() != "x" {
		t.Fatalf("local Password = %v, %v", pw, err)
	}
}
