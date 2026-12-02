package pleasant

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/pottom/harmos/internal/secret"
)

func TestCookieHeaderKeepsOnlyServerCookies(t *testing.T) {
	cs := []cdpCookie{
		{Name: "a", Value: "1", Domain: "pps.example.com", Path: "/"},
		{Name: "b", Value: "2", Domain: ".example.com", Path: "/"},
		{Name: "idp", Value: "x", Domain: "login.microsoftonline.com", Path: "/"},
		{Name: "evil", Value: "x", Domain: "ample.com", Path: "/"},
		{Name: "other", Value: "x", Domain: "pps.example.com", Path: "/web/"},
	}
	if got, want := cookieHeader(cs, "pps.example.com"), "a=1; b=2"; got != want {
		t.Fatalf("cookieHeader = %q, want %q", got, want)
	}
}

func TestLoginBrowserReusesValidSession(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "s=ok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("true"))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("HARMOS_BROWSER", "/nonexistent") // a browser launch would fail the test

	c := New(srv.URL, WithHTTPClient(srv.Client()))
	s, fresh, err := c.LoginBrowser(t.Context(), secret.New("s=ok"), func() { t.Fatal("browser should not open") })
	if err != nil || fresh || s.Reveal() != "s=ok" {
		t.Fatalf("got fresh=%v err=%v", fresh, err)
	}
	if ok, err := c.IsOfflineAvailable(t.Context()); err != nil || !ok {
		t.Fatalf("cookie not used for API calls: ok=%v err=%v", ok, err)
	}

	c = New(srv.URL, WithHTTPClient(srv.Client()))
	if _, _, err := c.LoginBrowser(t.Context(), secret.New("s=expired"), nil); err == nil {
		t.Fatal("expired session with no browser should fail")
	}
}

func TestSeedProfileCopiesLastUsedCookies(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("user data dir layout under test is the Linux one")
	}
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	src := filepath.Join(cfg, "microsoft-edge")
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(src, "Local State"), `{"profile":{"last_used":"Profile 1"}}`)
	write(filepath.Join(src, "Profile 1", "Network", "Cookies"), "jar")
	write(filepath.Join(src, "Profile 1", "History"), "private")

	dst := t.TempDir()
	seedProfile("/usr/bin/microsoft-edge", dst)
	if b, err := os.ReadFile(filepath.Join(dst, "Profile 1", "Network", "Cookies")); err != nil || string(b) != "jar" {
		t.Fatalf("cookies not copied: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "Profile 1", "History")); err == nil {
		t.Fatal("only the cookie store may be copied")
	}

	// A last_used that escapes the user data dir falls back to Default.
	write(filepath.Join(src, "Local State"), `{"profile":{"last_used":"../x"}}`)
	write(filepath.Join(src, "Default", "Cookies"), "default")
	dst = t.TempDir()
	seedProfile("/usr/bin/microsoft-edge", dst)
	if b, _ := os.ReadFile(filepath.Join(dst, "Default", "Cookies")); string(b) != "default" {
		t.Fatalf("want Default fallback, got %q", b)
	}
}
