package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/pottom/harmos/internal/secret"
	"github.com/pottom/harmos/internal/vault"
)

// An online-cache entry has no password in it: copying fetches it instead of
// reporting "no password", and the fetched one is what gets copied.
func TestOnlineEntryFetchesPasswordOnCopy(t *testing.T) {
	e := vault.Entry{ID: "e1", Source: "work", Title: "db", RemoteID: "srv-1"}
	m := up(New([]vault.Entry{e}, nil, "", 30*time.Second), tea.WindowSizeMsg{Width: 100, Height: 30})
	m = typeStr(m, "db")

	cmd := m.copySel("password")
	if cmd == nil || !strings.Contains(m.flash, "fetching") {
		t.Fatalf("copy should start a fetch, flash=%q", m.flash)
	}
	nm, _ := m.Update(pwFetchedMsg{id: "e1", then: "reveal", pw: secret.New("hunter2")})
	m = nm.(Model)
	if !m.reveal || m.password(m.selEntry()).Reveal() != "hunter2" {
		t.Fatalf("reveal=%v pw=%q", m.reveal, m.password(m.selEntry()).Reveal())
	}
	if m.copySel("password") == nil && strings.Contains(m.flash, "no password") {
		t.Fatalf("fetched password not used: %q", m.flash)
	}
}
