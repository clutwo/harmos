package pleasant

import (
	"net/http"
	"net/http/httptest"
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
