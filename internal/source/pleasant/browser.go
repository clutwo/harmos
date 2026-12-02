package pleasant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/pottom/harmos/internal/secret"
)

// BrowserLoginTimeout bounds how long harmos waits for the user to finish a
// SAML login in the browser.
const BrowserLoginTimeout = 5 * time.Minute

// LoginBrowser authenticates with the server's web session instead of the
// OAuth password grant, for servers that enforce SAML SSO (where the password
// grant is refused). The cached session is reused while the server accepts it;
// otherwise a browser opens on the server, the user signs in there (IdP, MFA),
// and the session cookie is read back over the DevTools protocol. waiting is
// called before the browser opens. fresh reports a new session to be saved.
func (c *Client) LoginBrowser(ctx context.Context, cached secret.Secret, waiting func()) (session secret.Secret, fresh bool, err error) {
	if !cached.IsZero() {
		c.cookie = cached
		if _, err := c.IsOfflineAvailable(ctx); err == nil {
			return cached, false, nil
		}
		c.cookie = secret.Secret{}
	}
	if waiting != nil {
		waiting()
	}
	accept := func(s secret.Secret) bool {
		c.cookie = s
		_, err := c.IsOfflineAvailable(ctx)
		return err == nil
	}
	s, err := browserSession(ctx, c.base, accept)
	if err != nil {
		c.cookie = secret.Secret{}
		return secret.Secret{}, false, err
	}
	return s, true, nil
}

// browserSession opens base in a Chromium-based browser with a throwaway
// profile and polls its cookies until accept takes the session for base's host.
// The profile (and with it the IdP cookies) is deleted when this returns.
func browserSession(ctx context.Context, base string, accept func(secret.Secret) bool) (secret.Secret, error) {
	u, err := url.Parse(base)
	if err != nil {
		return secret.Secret{}, err
	}
	bin, err := findBrowser()
	if err != nil {
		return secret.Secret{}, err
	}
	profile, err := os.MkdirTemp("", "harmos-browser-")
	if err != nil {
		return secret.Secret{}, err
	}
	defer func() { _ = os.RemoveAll(profile) }()
	seedProfile(bin, profile)

	ctx, cancel := context.WithTimeout(ctx, BrowserLoginTimeout)
	defer cancel()
	cmd := exec.Command(bin, "--user-data-dir="+profile, "--remote-debugging-port=0",
		"--no-first-run", "--no-default-browser-check", "--new-window", base+"/")
	if err := cmd.Start(); err != nil {
		return secret.Secret{}, fmt.Errorf("start browser: %w", err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	defer func() {
		_ = cmd.Process.Kill()
		<-exited // the profile can only be removed once the browser is gone
	}()

	wsURL, err := devToolsURL(ctx, profile, exited)
	if err != nil {
		return secret.Secret{}, err
	}
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return secret.Secret{}, fmt.Errorf("connect to browser: %w", err)
	}
	conn.SetReadLimit(16 << 20)
	defer func() { _ = conn.CloseNow() }()

	last := ""
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for i := 0; ; i++ {
		select {
		case <-ctx.Done():
			return secret.Secret{}, fmt.Errorf("browser login did not finish within %s", BrowserLoginTimeout)
		case <-exited:
			return secret.Secret{}, errors.New("browser closed before the login finished")
		case <-tick.C:
		}
		var res struct {
			Cookies []cdpCookie `json:"cookies"`
		}
		if err := cdpCall(ctx, conn, i+1, "Storage.getCookies", &res); err != nil {
			return secret.Secret{}, err
		}
		h := cookieHeader(res.Cookies, u.Hostname())
		// Ask the server only when the session changed, plus every 10s in case
		// it becomes valid without a cookie change.
		if h == "" || (h == last && i%10 != 0) {
			continue
		}
		last = h
		if accept(secret.New(h)) {
			_ = cdpCall(ctx, conn, -1, "Browser.close", nil)
			return secret.New(h), nil
		}
	}
}

// devToolsURL waits for the browser to write DevToolsActivePort into its
// profile (port on the first line, browser target path on the second).
func devToolsURL(ctx context.Context, profile string, exited <-chan struct{}) (string, error) {
	f := filepath.Join(profile, "DevToolsActivePort")
	for {
		if b, err := os.ReadFile(f); err == nil {
			if lines := strings.Fields(string(b)); len(lines) == 2 {
				return "ws://127.0.0.1:" + lines[0] + lines[1], nil
			}
		}
		select {
		case <-ctx.Done():
			return "", errors.New("browser did not expose the DevTools port")
		case <-exited:
			return "", errors.New("browser exited before it could be controlled (is another instance holding the profile?)")
		case <-time.After(200 * time.Millisecond):
		}
	}
}

type cdpCookie struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Domain string `json:"domain"`
	Path   string `json:"path"`
}

// cookieHeader builds the Cookie header the browser would send to host's API.
func cookieHeader(cs []cdpCookie, host string) string {
	var parts []string
	for _, c := range cs {
		d := strings.TrimPrefix(c.Domain, ".")
		if (host == d || strings.HasSuffix(host, "."+d)) && strings.HasPrefix("/api/", c.Path) {
			parts = append(parts, c.Name+"="+c.Value)
		}
	}
	return strings.Join(parts, "; ")
}

// cdpCall sends one DevTools command and decodes its result into out (nil
// ignores it). Events are not enabled, so every reply belongs to a command.
func cdpCall(ctx context.Context, conn *websocket.Conn, id int, method string, out any) error {
	msg, _ := json.Marshal(map[string]any{"id": id, "method": method})
	if err := conn.Write(ctx, websocket.MessageText, msg); err != nil {
		return fmt.Errorf("browser %s: %w", method, err)
	}
	if out == nil {
		return nil
	}
	for {
		_, b, err := conn.Read(ctx)
		if err != nil {
			return fmt.Errorf("browser %s: %w", method, err)
		}
		var r struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(b, &r) != nil || r.ID != id {
			continue
		}
		if r.Error != nil {
			return fmt.Errorf("browser %s: %s", method, r.Error.Message)
		}
		return json.Unmarshal(r.Result, out)
	}
}

// seedProfile copies the cookie store of the user's own browser profile into
// the throwaway one, so the IdP session (SSO) carries over and the user is not
// asked to sign in from scratch. The running browser cannot be driven instead:
// Chromium refuses remote debugging on its default profile. Best effort: when
// nothing is found, or the copy cannot be decrypted, the login page appears.
func seedProfile(bin, dst string) {
	src := userDataDir(bin)
	if src == "" {
		return
	}
	var ls struct {
		Profile struct {
			LastUsed string `json:"last_used"`
		} `json:"profile"`
	}
	if b, err := os.ReadFile(filepath.Join(src, "Local State")); err == nil {
		_ = json.Unmarshal(b, &ls)
	}
	name := ls.Profile.LastUsed
	if name == "" || filepath.Base(name) != name {
		name = "Default"
	}
	// Local State holds the cookie encryption key on Windows; the cookie DB
	// is Default/Cookies on older builds and Default/Network/Cookies on newer.
	for _, f := range []string{
		"Local State",
		filepath.Join(name, "Cookies"), filepath.Join(name, "Cookies-journal"),
		filepath.Join(name, "Network", "Cookies"), filepath.Join(name, "Network", "Cookies-journal"),
	} {
		b, err := os.ReadFile(filepath.Join(src, f))
		if err != nil {
			continue
		}
		out := filepath.Join(dst, f)
		if os.MkdirAll(filepath.Dir(out), 0o700) == nil {
			_ = os.WriteFile(out, b, 0o600)
		}
	}
}

// userDataDir is the default user data directory of the browser bin, or "".
func userDataDir(bin string) string {
	b := strings.ToLower(filepath.Base(bin))
	vendor := map[bool]string{true: "edge", false: "chrome"}[strings.Contains(b, "edge")]
	if strings.Contains(b, "chromium") {
		vendor = "chromium"
	}
	home, _ := os.UserHomeDir()
	cfg, _ := os.UserConfigDir() // ~/.config, ~/Library/Application Support, %AppData%
	dirs := map[string]map[string]string{
		"linux":   {"edge": filepath.Join(cfg, "microsoft-edge"), "chrome": filepath.Join(cfg, "google-chrome"), "chromium": filepath.Join(cfg, "chromium")},
		"darwin":  {"edge": filepath.Join(cfg, "Microsoft Edge"), "chrome": filepath.Join(cfg, "Google", "Chrome"), "chromium": filepath.Join(cfg, "Chromium")},
		"windows": {"edge": filepath.Join(home, "AppData", "Local", "Microsoft", "Edge", "User Data"), "chrome": filepath.Join(home, "AppData", "Local", "Google", "Chrome", "User Data"), "chromium": filepath.Join(home, "AppData", "Local", "Chromium", "User Data")},
	}
	d := dirs[runtime.GOOS][vendor]
	if d == "" || home == "" {
		return ""
	}
	if _, err := os.Stat(d); err != nil {
		return ""
	}
	return d
}

// findBrowser returns HARMOS_BROWSER, or the first Chromium-based browser found.
// Firefox is not supported: it no longer speaks the DevTools protocol.
func findBrowser() (string, error) {
	if b := os.Getenv("HARMOS_BROWSER"); b != "" {
		return b, nil
	}
	for _, n := range []string{
		"microsoft-edge", "microsoft-edge-stable", "google-chrome", "google-chrome-stable",
		"chromium", "chromium-browser", "msedge", "chrome",
		"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
	} {
		if p, err := exec.LookPath(n); err == nil {
			return p, nil
		}
	}
	return "", errors.New("no Chromium-based browser found (Edge, Chrome, Chromium); set HARMOS_BROWSER")
}
