package tui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/pottom/harmos/internal/config"
	"github.com/pottom/harmos/internal/edit"
	"github.com/pottom/harmos/internal/otp"
	"github.com/pottom/harmos/internal/search"
	"github.com/pottom/harmos/internal/theme"
	"github.com/pottom/harmos/internal/vault"
	"github.com/pottom/harmos/internal/version"
)

// brandVersion is the wordmark plus the build version, shown at the top of every
// tab. When the background check found a newer release, a yellow marker follows.
func (m Model) brandVersion() string {
	s := brand() + theme.Faded.Render("  "+version.Version)
	if m.latest != "" {
		s += " " + theme.Noted.Render("⬆ "+m.latest)
	}
	return s
}

// display-width aware helpers (spec §8a — never len()).
func dw(s string) int { return ansi.StringWidth(s) }

func trunc(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if ansi.StringWidth(s) <= w {
		return s
	}
	return ansi.Truncate(s, w, "…")
}

func pad(s string, w int) string {
	s = trunc(s, w)
	if d := dw(s); d < w {
		return s + strings.Repeat(" ", w-d)
	}
	return s
}

// folded is a string lowercased for searching, alongside the map back to where
// each of its bytes came from.
//
// Lowercasing can change a string's byte length: "İ" is two bytes and lowercases
// to a one-byte "i", "K" (U+212A KELVIN SIGN) is three and becomes one. An offset
// found in the lowered string is therefore not an offset in the original, and
// slicing the original with one lands inside a rune — which puts a style code
// between the two halves of a character and prints garbage.
//
// at has one entry per byte of lower, holding the original offset of the rune
// that byte belongs to, plus a final entry for the end. A match at [i, j) in the
// lowered string is at [at[i], at[j]) in the original, always on rune boundaries.
type folded struct {
	lower string
	at    []int
}

func fold(s string) folded {
	var b strings.Builder
	b.Grow(len(s))
	at := make([]int, 0, len(s)+1)
	for i, r := range s {
		l := unicode.ToLower(r)
		for range utf8.RuneLen(l) {
			at = append(at, i)
		}
		b.WriteRune(l)
	}
	return folded{lower: b.String(), at: append(at, len(s))}
}

// orig translates an offset in the lowered string back to the original.
func (f folded) orig(i int) int {
	if i >= len(f.at) {
		return f.at[len(f.at)-1]
	}
	return f.at[i]
}

// highlight renders s in the base style with every case-insensitive occurrence of
// q emphasized — grep --color for the search query.
func highlight(s, q string, base lipgloss.Style) string {
	if q == "" {
		return base.Render(s)
	}
	return highlightTerms(s, []string{strings.ToLower(q)}, base)
}

// highlightTerms renders s in base with every case-insensitive occurrence of any
// term emphasized — grep --color over a whole query (all its AND/OR terms), not
// just the raw input. Overlapping hits are merged so nested terms don't double up.
func highlightTerms(s string, terms []string, base lipgloss.Style) string {
	if len(terms) == 0 {
		return base.Render(s)
	}
	f := fold(s)
	type span struct{ a, b int }
	var spans []span
	for _, t := range terms {
		if t == "" {
			continue
		}
		for from := 0; ; {
			i := strings.Index(f.lower[from:], t)
			if i < 0 {
				break
			}
			a := from + i
			// Back to the original's coordinates before anything slices with it.
			spans = append(spans, span{f.orig(a), f.orig(a + len(t))})
			from = a + len(t)
		}
	}
	if len(spans) == 0 {
		return base.Render(s)
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].a < spans[j].a })

	var b strings.Builder
	pos := 0
	for _, sp := range spans {
		if sp.b <= pos { // fully inside an already-emphasized run
			continue
		}
		if sp.a > pos {
			b.WriteString(base.Render(s[pos:sp.a]))
			pos = sp.a
		}
		b.WriteString(theme.Hi.Render(s[pos:sp.b]))
		pos = sp.b
	}
	if pos < len(s) {
		b.WriteString(base.Render(s[pos:]))
	}
	return b.String()
}

func (m Model) View() string {
	if m.w < 40 || m.h < 10 {
		return m.tooSmall()
	}
	if m.locked {
		return m.unlockView()
	}
	if m.attach != attachNone {
		return m.attachView()
	}
	if m.help {
		return m.helpView()
	}
	if m.confirmUnlock != "" {
		return m.writeConfirmView()
	}
	if m.quitGuard {
		return m.quitGuardView()
	}
	if m.saveConflict != "" {
		return m.conflictView()
	}
	if m.saveConfirm {
		return m.saveConfirmView()
	}
	if m.saving {
		return m.savingView()
	}
	// Two exceptions, and for the same reason: they draw into the vault rather
	// than over it. The rename field arrives on the row it is renaming, and a
	// carried row is steered with the tree it is still sitting in.
	if m.edit != editNone && m.edit != editInline && m.edit != editCarry {
		return m.editorView()
	}
	switch m.tab {
	case tabSettings:
		return m.settingsView()
	case tabGenerate:
		return m.generateView()
	case tabChanges:
		return m.changesView()
	}
	return m.vaultBody() // browse, search, and entry detail share this frame
}

// tabIndicator is the small "Vault · Settings" marker shown bottom-right, the
// active tab in accent (switched with 1/2/3).
func (m Model) tabIndicator() string {
	var parts []string
	for _, t := range tabOrder() {
		// With the key that reaches it. The strip named four tabs and said
		// nothing about how to get to one; the digits were in the help, below
		// the fold.
		label := theme.Faded.Render(t.key) + " " + t.label
		// The Changes tab carries the pending count, so a dirty session is
		// visible without switching to it.
		if t.idx == tabChanges {
			if n := len(m.chg.Effective()); n > 0 {
				label += theme.Noted.Render(" " + itoa(n))
			}
		}
		plain := theme.Faded.Render(t.key+" ") + theme.Faded.Render(t.label)
		if m.tab == t.idx {
			plain = theme.Faded.Render(t.key+" ") + theme.Acc.Render(t.label)
		}
		parts = append(parts, plain+strings.TrimPrefix(label, theme.Faded.Render(t.key)+" "+t.label))
	}
	return strings.Join(parts, theme.Faded.Render(" · "))
}

func itoa(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return strconv.Itoa(n)
}

// spread puts left at the start and right at the end of a width-w line.
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// windowStart is the first visible index of a list of total items, rows tall,
// that keeps cursor in view — the scroll offset shared by the line builders and
// their scrollbars.
func windowStart(cursor, rows, total int) int {
	if rows <= 0 || total <= rows || cursor < rows {
		return 0
	}
	start := cursor - rows + 1
	if start > total-rows {
		start = total - rows
	}
	if start < 0 {
		start = 0
	}
	return start
}

// treeRailW is the width of the collapsed folder rail.
const treeRailW = 5

// leftPaneW is the width of the Vault tab's left pane — the folder tree, or the
// thin rail when collapsed. Shared by the layout and the mouse hit-tests so they
// always agree.
func (m Model) leftPaneW() int {
	if m.treeCollapsed {
		return treeRailW
	}
	return min(42, max(18, m.w*2/5))
}

// listPaneW is the entry pane's outer width: whatever the tree leaves, less the
// one-column gap between them.
func (m Model) listPaneW() int { return m.w - m.leftPaneW() - 1 }

// treeRail renders the collapsed folder pane: a thin bordered rail with the source
// icons stacked, so the tree is clearly still there (reopen with ctrl+b or a
// click).
func (m Model) treeRail(h int) string {
	i := ic()
	var lines []string
	for _, root := range m.roots {
		icon := i.folder
		if si, ok := m.sourceIcon(root.name); ok {
			icon = si
		}
		lines = append(lines, theme.Acc.Render(icon))
	}
	return box(i.folder, "", lines, treeRailW, h, false)
}

// panelRows is the visible row count of the folder-tree pane and of the
// table/results pane (which spends one row on its header) — the page size a
// PageUp/PageDown jump moves by.
func (m Model) panelRows() (tree, list int) {
	panelsH := max(3, m.h-3)
	return panelsH - 2, panelsH - 3
}

// clampIndex keeps a cursor inside [0, n) for a list of n items (0 when empty).
func clampIndex(i, n int) int {
	if n <= 0 || i < 0 {
		return 0
	}
	if i >= n {
		return n - 1
	}
	return i
}

func spread(left, right string, w int) string {
	gap := w - dw(left) - dw(right)
	if gap < 1 {
		gap = 1
	}
	return left + strings.Repeat(" ", gap) + right
}

// modal centres a content-sized panel with a hint beneath it. The hint is
// truncated like everything else: it used to be joined and placed untouched, so
// the attachment picker's 51-cell line made every row 52 columns on the 41-wide
// terminal the program declares as its minimum.
func (m Model) modal(title, info string, lines []string, hint string) string {
	inner := 0
	for _, ln := range lines {
		if d := dw(ln); d > inner {
			inner = d
		}
	}
	if t := dw(title) + dw(info) + 6; t > inner {
		inner = t
	}
	boxW := max(40, min(inner+4, m.w-4))

	// Height was never clamped, so a modal taller than the terminal simply ran
	// off it — and the one that does that first is the save confirmation, whose
	// top rows are the question and the "deleted permanently" warning. A
	// confirmation that can scroll its own warning off the screen is worse than
	// no confirmation.
	//
	// The tail is what is kept: the buttons and the hint are how you answer, and
	// the rows nearest them are the ones about this decision. A marker says the
	// rest is above.
	avail := max(3, m.h-2)
	if hint != "" {
		avail -= 2
	}
	if len(lines)+2 > avail {
		keep := max(1, avail-3)
		lines = append([]string{theme.Faded.Render("  ⋯ " + itoa(len(lines)-keep) + " more above — widen or heighten the window")},
			lines[len(lines)-keep:]...)
	}
	panel := box(title, info, lines, boxW, len(lines)+2, true)
	block := panel
	if hint != "" {
		block = lipgloss.JoinVertical(lipgloss.Center, panel, "",
			theme.Faded.Render(trunc(hint, max(4, m.w-2))))
	}
	return lipgloss.Place(max(1, m.w), max(1, m.h), lipgloss.Center, lipgloss.Center, block)
}

// footer is the bottom line: a hint on the left, the tab indicator on the right,
// with the hint truncated so the two never collide.
func (m Model) footer(left string) string {
	ti := m.tabIndicator()
	// On a narrow terminal the hint hits its floor and the indicator is what
	// overflows — spread only guarantees a gap, not a width. The indicator gives
	// way: which tab you are on is on the header too, and the keys are not.
	if room := m.w - dw(ti) - 2; room < 4 {
		ti = trunc(ti, max(0, m.w-6))
	}
	return spread(trunc(left, max(4, m.w-dw(ti)-2)), ti, m.w)
}

func (m Model) vaultBody() string {
	searchLine := m.searchLine()
	hint := m.hints()
	// The rename field owns the keyboard wherever it is open, the detail pane
	// included — so the detail's own hints must not overwrite the mode line, or
	// the reader is typing into a field with nothing on screen saying so.
	if m.detail && m.edit != editInline {
		var parts []string
		if e := m.selEntry(); e != nil {
			w, vis := m.detailViewport()
			if len(m.detailLines(e, w)) > vis {
				parts = append(parts, "↑↓ scroll")
			}
			parts = append(parts, "↵ copy password")
			// Only when it can actually be read. The footer promised the key
			// for any non-empty otp field, while the detail drew no row and the
			// key did nothing — so a malformed seed looked like harmos losing
			// the TOTP rather than declining to guess at it.
			if _, err := otp.Parse(e.TOTP); err == nil {
				parts = append(parts, "ctrl+t copy totp")
			}
			if len(e.Files) > 0 {
				parts = append(parts, "s save files")
			}
		} else {
			parts = append(parts, "↵ copy password")
		}
		parts = append(parts, "c copy get-cmd", "ctrl+r reveal", "esc back")
		hint = theme.Faded.Render(strings.Join(parts, " · "))
	}
	bottom := m.countdown() + "\n" + m.footer(hint)
	panelsH := max(3, m.h-3) // search line + countdown + footer

	leftW := m.leftPaneW()
	rightW := m.w - leftW - 1 // 1-column gap between panels

	flat := m.visible()
	treeRows := panelsH - 2
	var folders string
	if m.treeCollapsed {
		folders = m.treeRail(panelsH)
	} else {
		treeSB := boolToInt(len(flat) > treeRows) // scrollbar steals one content column
		folders = boxV("Folders", cursorInfo(m.tsel, len(flat)),
			m.treeLines(leftW-2-treeSB, treeRows), leftW, panelsH, m.focus == 0 && !m.showResults() && !m.detail,
			len(flat), windowStart(m.tsel, treeRows, len(flat)), 0)
	}

	var right string
	listRows := panelsH - 3 // one row is the table header
	switch {
	case m.detail:
		right = m.detailPane(rightW, panelsH)
	case m.showResults():
		sb := boolToInt(len(m.results) > listRows)
		right = boxV("Search results", fmt.Sprintf("%d", len(m.results)),
			m.resultLines(rightW-2-sb, panelsH-2), rightW, panelsH, true,
			len(m.results), windowStart(m.sel, listRows, len(m.results)), 1)
	default:
		f := m.currentFolder()
		title, info, n := "Entries", "", 0
		if f != nil {
			title, info, n = m.folderCrumb(flat, m.tsel), fmt.Sprintf("%d", len(f.entries)), len(f.entries)
		}
		sb := boolToInt(n > listRows)
		right = boxV(title, info, m.entryLines(rightW-2-sb, panelsH-2), rightW, panelsH, m.focus == 1,
			n, windowStart(m.esel, listRows, n), 1)
	}

	panels := lipgloss.JoinHorizontal(lipgloss.Top, folders, " ", right)
	return searchLine + "\n" + panels + "\n" + bottom
}

// cursorInfo is the "3/42" position marker for a panel's top border.
func cursorInfo(sel, n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%d/%d", sel+1, n)
}

func (m Model) settingsView() string {
	switch m.setMode {
	case setRemove:
		return m.removeConfirmView()
	case setForm:
		return m.formView()
	case setPrompt:
		return m.promptView()
	case setSyncing:
		return m.syncView()
	}

	// Same vertical frame as the Vault tab so nothing jumps when switching:
	// header line, panels, a context line, then the hints footer.
	panelsH := max(3, m.h-3)
	leftW := m.settingsLeftW()
	rightW := m.w - leftW - 1

	left := box("Settings", "", m.catLines(leftW-2), leftW, panelsH, m.focus == 0)

	var right string
	switch m.setCat {
	case catTheme:
		right = box("Theme  ·  live preview", m.themeName, m.themeLines(rightW-2), rightW, panelsH, m.focus == 1)
	case catIcons:
		right = box("Icons", onOff(nerd), m.iconsLines(rightW-2), rightW, panelsH, m.focus == 1)
	case catPrefs:
		right = box("Preferences", "", m.prefsLines(rightW-2), rightW, panelsH, m.focus == 1)
	default:
		profs := m.sources()
		right = box("Sources", fmt.Sprintf("%d", len(profs)), m.sourceLines(rightW-2, profs), rightW, panelsH, m.focus == 1)
	}

	panels := lipgloss.JoinHorizontal(lipgloss.Top, left, " ", right)
	return m.settingsHeader() + "\n" + panels + "\n" + m.settingsContext() + "\n" + m.footer(m.settingsHint())
}

// settingsHeader mirrors the Vault tab's search line: the wordmark plus a source
// count, so the top line sits at the same row on both tabs.
func (m Model) settingsHeader() string {
	left := m.brandVersion() + theme.Faded.Render("  ·  settings")
	right := theme.Faded.Render(plural(len(m.sources()), "source", "sources"))
	return spread(left, right, m.w)
}

// settingsContext is the line above the hints — the counterpart to the Vault
// countdown/provenance line. It shows the last action's status, else what the
// current selection points at.
func (m Model) settingsContext() string {
	if m.setStatus != "" {
		st := theme.Ok
		if m.setStatusBad {
			st = theme.Bad
		}
		return st.Render(trunc("  "+m.setStatus, m.w))
	}
	if m.setCat == catTheme {
		return theme.Faded.Render(trunc("  active theme · "+m.themeName, m.w))
	}
	if m.setCat == catIcons {
		return theme.Faded.Render(trunc("  Nerd Font icons · "+onOff(nerd), m.w))
	}
	if m.setCat == catPrefs {
		return theme.Faded.Render(trunc(fmt.Sprintf("  clipboard %ds · cache stale after %s", int(m.timeout.Seconds()), humanStale(m.staleAfter)), m.w))
	}
	profs := m.sources()
	if m.setSel < len(profs) {
		p := profs[m.setSel]
		loc := p.Path
		if p.Type == config.Pleasant {
			loc = p.URL
		}
		return theme.Faded.Render(trunc("  "+p.Name+" · "+loc, m.w))
	}
	return ""
}

// catLines renders the Settings category list (left pane).
func (m Model) catLines(w int) []string {
	var out []string
	for k, name := range settingsCats {
		if k == m.setCat {
			st := theme.Hi
			if m.focus == 0 {
				st = theme.SelRow.Width(w)
			}
			out = append(out, st.Render(trunc("▸ "+name, w)))
			continue
		}
		out = append(out, "  "+theme.Strong.Render(name))
	}
	return out
}

// sourceLines renders the Sources table (right pane). Every line carries a
// one-cell left padding so the table lines up with the Theme/Icons panes, which
// indent their content.
func (m Model) sourceLines(w int, profs []config.Source) []string {
	i := ic()
	iw := w - 2 // reserve the leading pad columns, matching the other panes
	nameW, typeW, kfW, statW := 18, 9, 14, 18
	locW := max(8, iw-nameW-typeW-kfW-statW-6)
	out := []string{"  " + theme.Dimmed.Render(pad("NAME", nameW)+" "+pad("TYPE", typeW)+" "+pad("LOCATION", locW)+" "+pad("KEYFILE", kfW)+" STATUS")}
	if len(profs) == 0 {
		if m.onboarding {
			out = append(out, "",
				"  "+theme.Strong.Render("Welcome to harmos."),
				"", "  "+theme.Faded.Render("Add your first source to get started:"),
				"  "+theme.Faded.Render("a local KeePass ")+theme.Dimmed.Render(".kdbx")+theme.Faded.Render(" file, or a Pleasant Password Server."),
				"", "  "+theme.Acc.Render("press 'a' to add one"))
		} else {
			out = append(out, "", theme.Faded.Render("  no sources yet — press 'a' to add one"))
		}
		return out
	}
	for k, p := range profs {
		sicon := i.kdbx
		loc := p.Path
		if p.Type == config.Pleasant {
			sicon, loc = i.pps, p.URL
		}
		kf := i.none
		if p.Keyfile != "" {
			kf = filepath.Base(p.Keyfile)
		}
		// STATUS mirrors the unlock screen: cache freshness / credential state.
		badge, kind := sourceBadge(p, m.staleAfter)
		dot, bst := badgeDot(kind)
		badge = trunc(badge, statW-2)

		if k == m.setSel && m.focus == 1 {
			// selected row: the source's own type icon, not a ▸ arrow (as elsewhere)
			plain := pad(sicon+" "+p.Name, nameW) + " " + pad(string(p.Type), typeW) + " " + pad(trunc(loc, locW), locW) + " " + pad(trunc(kf, kfW), kfW) + " " + dot + " " + badge
			out = append(out, theme.SelRow.Width(w).Render(trunc("  "+plain, w)))
			continue
		}
		out = append(out,
			"  "+theme.Acc.Render(sicon)+" "+theme.Strong.Render(pad(trunc(p.Name, nameW-2), nameW-2))+" "+
				theme.Dimmed.Render(pad(string(p.Type), typeW))+" "+
				theme.Dimmed.Render(pad(trunc(loc, locW), locW))+" "+
				theme.Faded.Render(pad(trunc(kf, kfW), kfW))+" "+
				bst.Render(dot+" "+badge))
	}
	return out
}

// settingsHint is the footer for the Settings tab, contextual to focus/category.
func (m Model) settingsHint() string {
	switch {
	case m.focus == 0:
		return theme.Faded.Render("↑↓ pick · →/↵ open")
	case m.setCat == catTheme:
		return theme.Faded.Render("↑↓ preview · ↵ save · ← back")
	case m.setCat == catIcons:
		return theme.Faded.Render("space toggle Nerd Font · ← back")
	case m.setCat == catPrefs:
		return theme.Faded.Render("↑↓ pick · ←/→ adjust · esc back")
	default:
		return theme.Faded.Render("↑↓ select · a add · e edit · s sync · p save-pw · x clear-pw · d remove · ← back")
	}
}

// prefsLines is the Preferences pane: editable, persistent app settings.
func (m Model) prefsLines(w int) []string {
	row := func(idx int, label, val string) string {
		if m.focus == 1 && m.prefSel == idx {
			return theme.SelRow.Width(w).Render(trunc("▸ "+pad(label, 20)+val+"  −/+", w))
		}
		return "  " + theme.Strong.Render(pad(label, 20)) + theme.Hi.Render(val) + theme.Faded.Render("  −/+")
	}
	return []string{
		"",
		row(0, "Clipboard timeout", fmt.Sprintf("%ds", int(m.timeout.Seconds()))),
		row(1, "Cache stale after", humanStale(m.staleAfter)),
		"",
		"  " + theme.Faded.Render("How long a copied secret stays on the clipboard"),
		"  " + theme.Faded.Render("before it is cleared, and when a Pleasant cache"),
		"  " + theme.Faded.Render("is flagged stale in STATUS."),
	}
}

// humanStale formats the cache threshold as whole days when possible, else hours.
func humanStale(d time.Duration) string {
	if h := int(d.Hours()); h%24 == 0 {
		return fmt.Sprintf("%dd", h/24)
	}
	return fmt.Sprintf("%dh", int(d.Hours()))
}

// onOff renders a boolean as "on"/"off".
func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// iconsLines is the Icons category pane: the current state plus a live glyph
// preview, so the user can tell whether their terminal has a Nerd Font.
func (m Model) iconsLines(_ int) []string {
	i := ic()
	state, st := "off", theme.Faded
	if nerd {
		state, st = "on", theme.Ok
	}
	preview := i.pps + "  " + i.kdbx + "  " + i.folder + "  " + i.keyfile + "  " + i.user + "  " + i.link + "  " + i.tag + "  " + i.clock
	return []string{
		"  " + theme.Dimmed.Render("Nerd Font icons  ") + st.Render(state),
		"",
		"  " + theme.Dimmed.Render("preview") + "   " + theme.Acc.Render(preview),
		"",
		"  " + theme.Faded.Render("Turn off if the icons show as boxes (□) —"),
		"  " + theme.Faded.Render("your terminal has no Nerd Font."),
		"",
		"  " + theme.Faded.Render("HARMOS_NERDFONT overrides this when set."),
	}
}

// brand is the small two-tone "harmos" wordmark.
func brand() string {
	return theme.Acc.Bold(true).Render("har") + theme.Hi.Bold(true).Render("mos")
}

// sourceIcon returns the type glyph for a source (pps server / kdbx file), as in
// the Settings sources pane. ok is false when the source's type isn't known
// (e.g. no config), so the caller can keep the folder icon.
func (m Model) sourceIcon(name string) (string, bool) {
	i := ic()
	switch m.srcType[name] {
	case config.Pleasant:
		return i.pps, true
	case config.Kdbx:
		return i.kdbx, true
	default:
		return "", false
	}
}

// plural formats a count with a singular/plural word.
func plural(n int, one, many string) string {
	w := many
	if n == 1 {
		w = one
	}
	return fmt.Sprintf("%d %s", n, w)
}

func (m Model) searchLine() string {
	glyph := theme.Faded.Render("  /  ")
	if m.searchMode {
		glyph = theme.Acc.Render("  /  ")
	}
	left := m.brandVersion() + glyph + m.input.View()
	right := theme.Faded.Render(plural(m.nSrc, "source", "sources"))
	if m.showResults() {
		right = theme.Dimmed.Render(plural(len(m.results), "match", "matches"))
	}
	// Shown while searching too. It used to be replaced by the match count —
	// exactly when "nothing found" is the wrong conclusion to draw, because a
	// whole source is missing from what was searched.
	if n := len(m.excluded); n > 0 {
		right += theme.Bad.Render(fmt.Sprintf("  ⚠ %d unavailable", n))
	}
	// The search box takes whatever the brand and the badge leave. It used to
	// take its natural width and push the line past the terminal — 57 columns on
	// a 41-column screen, on the surface the program opens on.
	if room := m.w - dw(right) - 2; dw(left) > room {
		left = trunc(left, max(4, room))
	}
	return spread(left, right, m.w)
}

// treeMinName is how much room a folder's name keeps whatever its depth.
//
// Enough to tell two folders apart, which is the whole job of the row. Nine
// levels deep in a narrow pane the indent used to take the lot, leaving rows
// rendered as a lone ellipsis — present, countable, and impossible to act on.
const treeMinName = 10

// treeIndent is the depth's two-space ladder, given up when the name would have
// nowhere left to go.
//
// The name identifies the row; the indent decorates it, and between the two
// there is no contest. Past the point where the ladder would crowd the name out
// it stops growing and takes a "‹" instead, which says the depth drawn is not
// the depth — the panel's own title carries the real path.
func treeIndent(depth, w int) string {
	full := depth * 2
	room := w - treeMinName - 2 // the icon and the space after it
	if room < 2 || full <= room {
		return strings.Repeat("  ", depth)
	}
	return "‹" + strings.Repeat(" ", room-1)
}

func (m Model) treeLines(w, rows int) []string {
	flat := m.visible()
	i := ic()
	counts := m.matchCounts() // nil unless searching; a heat map of where hits are
	start := windowStart(m.tsel, rows, len(flat))
	end := min(start+rows, len(flat))

	changed := m.changeStates()

	var out []string
	for k := start; k < end; k++ {
		n := flat[k].node
		indent := treeIndent(flat[k].depth, w)
		icon := i.folder
		if len(n.children) > 0 && n.expanded {
			icon = i.folderOpen
		}
		if flat[k].depth == 0 { // a source root — mark it by type, like Settings
			if si, ok := m.sourceIcon(n.name); ok {
				icon = si
			}
		}

		// count: while searching, the accent match count on folders that have hits;
		// otherwise the faded entry count.
		countN, countStyle := len(n.entries), theme.Faded
		if counts != nil {
			countN, countStyle = counts[n], theme.Acc
		}
		count := ""
		if countN > 0 {
			count = fmt.Sprintf(" %d", countN)
		}
		// A source root also carries its write lock, so the state is visible
		// without opening anything.
		badge, badgePlain, badgeW := "", "", 0
		if flat[k].depth == 0 {
			if b := m.lockBadge(n.source); b != "" {
				badge, badgeW = "  "+b, m.lockBadgeWidth(n.source)
				badgePlain = "  " + ansi.Strip(b)
			}
		}
		// What is in hand rides along with the cursor, so the answer to "where
		// would this land" sits on the row it would land on rather than only in
		// the footer — and its colour is the other answer, whether it may.
		if k == m.tsel && m.edit == editCarry {
			plain, styled := m.carryTag(w)
			badge, badgePlain, badgeW = styled, plain, dw(plain)
		}
		nameW := max(1, w-badgeW)

		if m.renamingRow(n.id, true) {
			// The row keeps its indent and its icon — what is being renamed has
			// to stay recognisable while you rename it — and the name becomes
			// the field.
			out = append(out, theme.Faded.Render(indent+icon)+" "+
				m.inlineField(nameW-dw(indent)-dw(icon)-1))
			continue
		}

		chg := changed[n]
		nameStyle, iconStyle, markerStyle, markerGlyph := m.treeRowStyle(n, chg)
		if m.carriedRow(n.id) {
			// In hand: it is still where it was until it is dropped, and the row
			// has to say that it is the one being moved rather than the one the
			// cursor happens to be on — those are two different rows now.
			nameStyle, iconStyle, markerStyle = theme.Noted, theme.Noted, theme.Noted
			markerGlyph = ic().moved
		}
		marker, markerPlain := "", ""
		if markerGlyph != "" {
			marker = markerStyle.Render(markerGlyph)
			markerPlain = " " + markerGlyph
		}

		if counts != nil && counts[n] == 0 { // searching: dim folders with no hits
			nameStyle, iconStyle = theme.Dimmed, theme.Faded
		}

		if k == m.tsel {
			// Rendered in pieces rather than as one flat string, so the icon
			// keeps its own colour under the cursor: what a row *is* does not
			// change because the cursor is on it. The badge and the marker
			// belong inside the row too — the selection pads to the full width,
			// and anything appended afterwards is pushed past the edge and
			// clipped, which looked like the padlock vanishing whenever the
			// cursor landed on a source.
			bg := lipgloss.NoColor{}
			var back lipgloss.TerminalColor = bg
			if m.focus == 0 && !m.showResults() {
				back = theme.SelBg
			}
			segs := []rowSeg{
				{indent + icon, iconStyle},
				{" " + trunc(n.name, max(1, nameW-dw(indent)-dw(icon)-1-dw(count)-dw(markerPlain))), selRowStyle(nameStyle, chg.own)},
				{count, countStyle},
			}
			if markerGlyph != "" {
				segs = append(segs, rowSeg{" " + markerGlyph, markerStyle})
			}
			out = append(out, paintRow(segs, badgePlain, nameW+badgeW, back))
			continue
		}

		name := nameStyle.Render(trunc(n.name, max(1, nameW-dw(indent)-2-dw(count)-dw(markerPlain))))
		row := iconStyle.Render(indent+icon) + " " + name + countStyle.Render(count)
		if marker != "" {
			row += " " + marker
		}
		out = append(out, row+badge)
	}
	return out
}

// entryCols is the entry table's column layout for a pane of this width.
//
// No password column: every entry has one, so a column of dots carries no
// information. Title + Username by default; when the pane is wide enough (e.g.
// the tree is collapsed, or a big terminal) an extra URL column earns its keep.
//
// Shared, because the inline rename field has to be exactly as wide as the Title
// cell it replaces, and a second copy of this arithmetic would drift.
func entryCols(w int) (titleW, userW, urlW int, urlCol bool) {
	urlCol = w >= 64
	titleW = max(8, w*13/20)
	userW = max(6, w-titleW-1)
	if urlCol {
		titleW = max(8, w*2/5)
		userW = max(6, w*3/10)
		urlW = max(6, w-titleW-userW-2)
	}
	return titleW, userW, urlW, urlCol
}

func (m Model) entryLines(w, rows int) []string {
	f := m.currentFolder()
	titleW, userW, urlW, urlCol := entryCols(w)
	header := pad("Title", titleW) + " " + pad("Username", userW)
	if urlCol {
		header += " URL"
	}
	out := []string{theme.Dimmed.Render(header)}
	if f == nil || len(f.entries) == 0 {
		out = append(out, theme.Faded.Render("  (no entries here — open a sub-folder)"))
		return out
	}
	states := m.chg.State()
	doomedFolder := m.doomedFolders()
	parents := m.folderParents()
	// Which deletion is taking this entry's folder, so a row inside a folder
	// staged for permanent deletion does not read as bin-bound.
	goingWith := func(groupID string) edit.State {
		if st := doomedFolder[groupID]; st != 0 {
			return st
		}
		seen := map[string]bool{}
		for p := parents[groupID]; p != "" && !seen[p]; p = parents[p] {
			seen[p] = true
			if st := doomedFolder[p]; st != 0 {
				return st
			}
		}
		return edit.Unchanged
	}
	avail := max(1, rows-1)
	start := windowStart(m.esel, avail, len(f.entries))
	end := min(start+avail, len(f.entries))
	for k := start; k < end; k++ {
		e := f.entries[k]
		// An entry in a folder staged for deletion is going too, and says so —
		// without a marker, since nothing was staged against the entry itself.
		state, staged := states[e.ID], true
		if with := goingWith(e.GroupID); state == 0 && with != 0 {
			state, staged = with, false
		}
		if m.renamingRow(e.ID, false) {
			// The username and URL stay where they are, so the row still reads
			// as the entry it is while its title is in hand — and the field
			// starts in the title column, not in the marker's.
			line := " " + m.inlineField(titleW-2) + " " +
				theme.Dimmed.Render(pad(e.Username, userW))
			if urlCol {
				line += " " + theme.Dimmed.Render(trunc(e.URL, urlW))
			}
			out = append(out, line)
			continue
		}
		if k == m.esel && m.focus == 1 {
			_, marker := changeStyle(state)
			plain := pad(marker+" "+e.Title, titleW) + " " + pad(e.Username, userW)
			if urlCol {
				plain += " " + e.URL
			}
			out = append(out, selRowStyle(theme.SelRow.Width(w), state).Render(trunc(plain, w)))
			continue
		}
		titleStyle, marker := changeStyle(state)
		markerStyle := titleStyle
		if m.carriedRow(e.ID) {
			// In hand. It is still filed here until it is dropped, and the row
			// has to say it is the one being moved — the tree cursor is
			// somewhere else entirely by then.
			titleStyle, markerStyle, marker = theme.Noted, theme.Noted, ic().moved
		}
		if !staged {
			// Going because its folder is going. The marker is faded rather than
			// absent: something has to say so without colour, but it is a
			// consequence of one decision elsewhere, not a decision here.
			markerStyle = theme.Faded
		}
		// A deleted row is deleted all the way across: title, username and URL.
		// Striking the title alone read as "this title is going", which is not
		// what is about to happen, and left the row looking half-marked.
		rest := theme.Dimmed
		if state.Deleting() {
			rest = titleStyle
		}
		line := markerStyle.Render(marker+" ") +
			titleStyle.Render(pad(trunc(e.Title, titleW-2), titleW-2)) + " " +
			rest.Render(pad(trunc(e.Username, userW), userW))
		if urlCol {
			line += " " + rest.Render(trunc(e.URL, urlW))
		}
		out = append(out, line)
	}
	return out
}

// resultLines are the ranked search results shown in the right panel. Every row
// carries three things so a search is unambiguous: the entry (Title), where it
// lives (Where — source and folder, keeping the identifying tail), and what the
// query hit (Match — the field name and a highlighted excerpt). Many Pleasant
// entries have no title, so the folder tail is often the only identity.
func (m Model) resultLines(w, rows int) []string {
	i := ic()
	titleW := max(8, w*3/10)
	locW := max(10, w*7/20)
	matchW := max(6, w-titleW-locW-2)
	out := []string{theme.Dimmed.Render(pad("Title", titleW) + " " + pad("Where", locW) + " Match")}
	if len(m.results) == 0 {
		out = append(out, theme.Faded.Render("  nothing matches — esc clears"))
		return out
	}
	avail := max(1, rows-1)
	start := windowStart(m.sel, avail, len(m.results))
	end := min(start+avail, len(m.results))
	terms := search.HighlightTerms(m.input.Value())
	for k := start; k < end; k++ {
		r := m.results[k]
		e := r.Entry

		title, titleSt := e.Title, theme.Strong
		if title == "" {
			title, titleSt = "(untitled)", theme.Faded
		}
		loc := locString(e, locW)
		val := matchedFieldValue(e, r.Field) // "" for a title match or a secret field

		// The Match cell: field name + excerpt, or just the field, or "title".
		field, snip := r.Field, ""
		if field == "" {
			field = "title"
		}
		if val != "" {
			snip = snippet(val, terms, max(6, matchW-dw(field)-1))
		}

		// d works from this list, so the rows have to be able to say so. Without
		// this the only sign a result had been staged was in the tree behind it,
		// which is not on screen while a search is.
		state := m.chg.StateOf(e.ID)
		if state == edit.Unchanged {
			state = m.goingWithFolder(e.ID)
		}
		lead, leadSt := i.entry, theme.Faded
		if state != edit.Unchanged {
			st, marker := changeStyle(state)
			lead, leadSt, titleSt = strings.TrimSpace(marker), st, st
		}

		// r works from this list too, so the field has to be able to appear in
		// it. Without this the reader was left in rename mode with the row
		// rendering exactly as before, typing into nothing.
		if m.renamingRow(e.ID, false) {
			out = append(out, " "+m.inlineField(titleW-2)+" "+
				theme.Dimmed.Render(pad(loc, locW))+" "+theme.Faded.Render(field))
			continue
		}

		if k == m.sel {
			match := field
			if snip != "" {
				match += " " + snip
			}
			plain := pad(lead+" "+title, titleW) + " " + pad(loc, locW) + " " + match
			out = append(out, selRowStyle(theme.SelRow.Width(w), state).Render(trunc(plain, w)))
			continue
		}

		matchCell := theme.Acc.Render(field)
		if snip != "" {
			matchCell += " " + highlightTerms(snip, terms, theme.Dimmed)
		}
		out = append(out,
			leadSt.Render(lead+" ")+
				highlightTerms(pad(trunc(title, titleW-2), titleW-2), terms, titleSt)+" "+
				theme.Dimmed.Render(pad(loc, locW))+" "+matchCell)
	}
	return out
}

// locString is an entry's "source · folder" location fitted to w, keeping the
// tail of the path (the leaf folder identifies an untitled entry) rather than the
// source prefix.
func locString(e vault.Entry, w int) string {
	if e.Path == "" {
		return trunc(e.Source, w)
	}
	avail := w - dw(e.Source) - 3 // " · "
	if avail < 4 {
		return trunc(e.Source+" · "+e.Path, w)
	}
	return e.Source + " · " + truncLeft(e.Path, avail)
}

// truncLeft truncates from the left, keeping the last w cells with a leading "…"
// — for paths, where the tail (the leaf) is the identifying part.
func truncLeft(s string, w int) string {
	if dw(s) <= w {
		return s
	}
	r := []rune(s)
	for j := range r {
		if dw(string(r[j:])) <= w-1 {
			return "…" + string(r[j:])
		}
	}
	return trunc(s, w)
}

// matchedFieldValue is the plain text of the field the search matched (r.Field),
// so the results can show an excerpt. It returns "" for a title match (the title
// is already shown, highlighted) and for a protected custom field (never surface
// a secret value — the field name matched, not the value).
func matchedFieldValue(e vault.Entry, field string) string {
	switch field {
	case "user":
		return e.Username
	case "url":
		return e.URL
	case "path":
		return e.Path
	case "tags":
		return strings.Join(e.Tags, ", ")
	case "notes":
		return strings.Join(strings.Fields(strings.ReplaceAll(e.Notes, "\n", " ")), " ")
	case "file":
		names := make([]string, len(e.Files))
		for i, f := range e.Files {
			names[i] = f.Name
		}
		return strings.Join(names, ", ")
	case "source":
		return "" // the Where column already names the source
	case "":
		return ""
	default:
		for _, f := range e.Custom {
			if f.Name == field {
				if f.Protected {
					return ""
				}
				return f.Value
			}
		}
	}
	return ""
}

// snippet is a short excerpt of val centered on the first query term, ellipsized,
// width cells wide — grep's match context for a result row.
func snippet(val string, terms []string, width int) string {
	if width < 6 {
		width = 6
	}
	f := fold(val)
	pos := -1
	for _, t := range terms {
		if t == "" {
			continue
		}
		// In the original's coordinates: pos slices val below, and lowercasing
		// can change how many bytes a rune takes.
		if idx := strings.Index(f.lower, t); idx >= 0 {
			if o := f.orig(idx); pos < 0 || o < pos {
				pos = o
			}
		}
	}
	if pos <= 0 { // no hit (a name-only match) or hit at the start — show from the top
		return trunc(val, width)
	}
	const ctx = 12 // keep a little context before the match
	start := utf8.RuneCountInString(val[:pos])
	runes := []rune(val)
	from := max(0, start-ctx)
	if from > 0 { // snap to a word boundary so the excerpt doesn't begin mid-word
		j := from
		for j < start && runes[j] != ' ' {
			j++
		}
		if j < start {
			from = j + 1
		}
	}
	prefix := ""
	if from > 0 {
		prefix = "…"
	}
	return trunc(prefix+string(runes[from:]), width)
}

// detailView shows the selected entry inside a titled box.
// detailPane is the selected entry expanded into the right panel (a split with
// the folder tree still on the left), sized to w×h.
// detailLines builds the full (unwindowed) content of the entry-detail pane.
func (m Model) detailLines(e *vault.Entry, w int) []string {
	i := ic()
	inW := w - 2

	// one field row: icon + label on the left, the value in the middle, and a dim
	// copy/reveal key tucked to the right.
	terms := search.HighlightTerms(m.input.Value()) // active query: highlight field matches, grep-style
	rowW := inW - 2                                 // leave a 2-cell right margin, mirroring the left indent
	row := func(icon, label, value string, vst lipgloss.Style, key string) string {
		lead := "  " + theme.Acc.Render(icon) + "  " + theme.Dimmed.Render(pad(label, 9))
		right := ""
		if key != "" {
			right = theme.Faded.Render(key)
		}
		avail := max(4, rowW-dw(lead)-dw(right)-1)
		return spread(lead+highlightTerms(trunc(value, avail), terms, vst), right, rowW)
	}

	user, userKey, userSt := e.Username, "ctrl+u", theme.Strong
	if user == "" {
		user, userKey, userSt = "—", "", theme.Faded
	}

	pwVal, pwSt, pwKey := strings.Repeat("•", 12), theme.Acc, "ctrl+r"
	if m.reveal {
		pwVal, pwSt, pwKey = m.password(e).Reveal(), theme.Hi, "ctrl+r"
	}

	b := []string{""}
	// Renaming from in here needs the field in here. r used to put the model in
	// rename mode with nothing on screen to show for it: the pane rendered
	// unchanged, so every keystroke went into a field the reader could not see
	// and ↵ staged whatever had been typed blind.
	if m.renamingRow(e.ID, false) {
		lead := "  " + theme.Acc.Render(i.entry) + "  " + theme.Dimmed.Render(pad("name", 9))
		b = append(b, spread(lead+m.inlineField(max(8, rowW-dw(lead)-1)), "", rowW))
	}
	b = append(b,
		row(i.user, "user", user, userSt, userKey),
		row(i.keyfile, "password", pwVal, pwSt, pwKey),
	)
	if e.TOTP != "" {
		if k, err := otp.Parse(e.TOTP); err == nil {
			now := time.Now()
			code := k.Code(now)
			if len(code) == 6 {
				code = code[:3] + " " + code[3:] // 428 913
			}
			b = append(b, row(i.clock, "totp", code, theme.Hi, fmt.Sprintf("%ds · ctrl+t", k.Remaining(now))))
		}
	}
	if e.URL != "" {
		b = append(b, row(i.link, "url", e.URL, theme.Dimmed, "ctrl+o"))
	}
	if len(e.Tags) > 0 {
		b = append(b, row(i.tag, "tags", strings.Join(e.Tags, ", "), theme.Dimmed, ""))
	}
	if len(e.Custom) > 0 {
		b = append(b, "", "  "+theme.Acc.Render(i.entry)+"  "+theme.Dimmed.Render("fields"))
		nameW := 0
		for _, f := range e.Custom {
			nameW = max(nameW, dw(f.Name))
		}
		nameW = min(nameW, 22)
		for _, f := range e.Custom {
			val, vst := f.Value, theme.Strong
			if f.Protected {
				if m.reveal {
					vst = theme.Hi
				} else {
					val, vst = strings.Repeat("•", 8), theme.Acc
				}
			}
			name := theme.Dimmed.Render(pad(trunc(f.Name, nameW), nameW))
			b = append(b, "     "+name+"  "+highlightTerms(trunc(val, max(4, rowW-7-nameW)), terms, vst))
		}
	}
	if !e.Modified.IsZero() {
		b = append(b, row(i.clock, "modified", e.Modified.Format("2006-01-02"), theme.Dimmed, ""))
	}
	if !e.Expiry.IsZero() {
		date := e.Expiry.Format("2006-01-02")
		txt, st := "expires "+date, theme.Dimmed
		switch d := time.Until(e.Expiry); {
		case d < 0:
			txt, st = "expired "+date, theme.Bad
		case d < 14*24*time.Hour:
			txt, st = "expires "+date+" · soon", theme.Bad
		}
		b = append(b, row(i.clock, "expiry", txt, st, ""))
	}
	if len(e.Files) > 0 {
		b = append(b, "", "  "+theme.Acc.Render(i.kdbx)+"  "+theme.Dimmed.Render("attachments · s saves them"))
		for _, a := range e.Files {
			b = append(b, "     "+theme.Strong.Render(trunc(a.Name, rowW-16))+"  "+theme.Faded.Render(humanBytes(int64(a.Size()))))
		}
	}
	if e.Notes != "" {
		b = append(b, "", "  "+theme.Acc.Render(i.note)+"  "+theme.Dimmed.Render("notes"))
		notes := strings.ReplaceAll(e.Notes, "\r\n", "\n")
		for _, ln := range strings.Split(ansi.Wrap(notes, rowW-2, " -"), "\n") {
			b = append(b, "     "+highlightTerms(ln, terms, theme.Faded))
		}
	}

	return b
}

// detailPane renders the selected entry, windowed by detailScroll so long notes
// scroll instead of overflowing the panel.
func (m Model) detailPane(w, h int) string {
	e := m.selEntry()
	if e == nil {
		return box("Entry", "", nil, w, h, true)
	}
	lines := m.detailLines(e, w)
	visible := max(1, h-2)
	scroll := clampScroll(m.detailScroll, len(lines), visible)
	title := m.breadcrumb(e)
	if terms := search.HighlightTerms(m.input.Value()); len(terms) > 0 { // highlight the query in the breadcrumb too
		title = highlightTerms(title, terms, theme.Strong)
	}
	// What is staged against this entry, on the frame. d works from in here, and
	// the pane the reader is looking at while they press it said nothing about
	// what they had just done — the tree behind it did, which is the one place
	// they were not looking.
	return boxV(title, m.stateBadge(e.ID), lines[scroll:min(scroll+visible, len(lines))], w, h, true, len(lines), scroll, 0)
}

// detailViewport is the width and visible-line count of the detail pane, matching
// vaultBody's layout, so scroll bounds line up with what's rendered.
func (m Model) detailViewport() (w, visible int) {
	panelsH := max(3, m.h-3)
	leftW := m.leftPaneW()
	return m.w - leftW - 1, max(1, panelsH-2)
}

func clampScroll(scroll, total, visible int) int {
	maxOff := total - visible
	if maxOff < 0 {
		maxOff = 0
	}
	if scroll < 0 {
		return 0
	}
	if scroll > maxOff {
		return maxOff
	}
	return scroll
}

// breadcrumb is the entry's full trail — "source › folder › … › title" — shown
// in the detail panel's top border, with the source's type icon in front.
func (m Model) breadcrumb(e *vault.Entry) string {
	crumbs := []string{e.Source}
	for _, seg := range strings.Split(e.Path, "/") {
		if seg != "" {
			crumbs = append(crumbs, seg)
		}
	}
	crumbs = append(crumbs, e.Title)
	trail := strings.Join(crumbs, " › ")
	if si, ok := m.sourceIcon(e.Source); ok {
		return si + " " + trail
	}
	return trail
}

func (m Model) countdown() string {
	if m.remaining <= 0 {
		if m.flash != "" {
			return theme.Ok.Render(trunc("  "+m.flash, m.w))
		}
		// idle: show where the selected entry lives, rather than a dead line
		if e := m.selEntry(); e != nil {
			loc := e.Source
			if e.Path != "" {
				loc += " · " + e.Path
			}
			return theme.Faded.Render(trunc("  "+loc, m.w))
		}
		return ""
	}
	sec := theme.Acc
	if m.remaining <= 5 {
		sec = theme.Bad
	}
	secTxt := sec.Render(fmt.Sprintf(" %2ds ", m.remaining))
	prefix := theme.Dimmed.Render("copied ") + theme.Hi.Render(m.copiedWhat) + theme.Dimmed.Render(" · ")

	// The label (seconds + "copied X · <where>") comes first in the budget; the bar
	// gets what's left, capped so it never crowds the label off the line.
	const barMax = 32
	fixed := dw(secTxt) + dw(prefix) + 3 // leading space, a gap, the ▐ cap
	barW := min(barMax, m.w-fixed-dw(m.copied))
	if barW < 6 {
		// no room for a bar — just seconds + label, truncated to fit
		provW := max(4, m.w-dw(secTxt)-dw(prefix)-1)
		return secTxt + prefix + theme.Strong.Render(trunc(m.copied, provW))
	}
	total := int(m.timeout.Seconds())
	if total < 1 {
		total = 1
	}
	filled := min(m.remaining*barW/total, barW)
	bar := theme.Acc.Render("▐"+strings.Repeat("█", filled)) + theme.Faded.Render(strings.Repeat("░", barW-filled))
	provW := max(4, m.w-dw(bar)-dw(secTxt)-dw(prefix)-3)
	return " " + bar + secTxt + " " + prefix + theme.Strong.Render(trunc(m.copied, provW))
}

// hints is the footer's left half: what the keys do here.
//
// It says different things on an unlocked source, because otherwise the editing
// keys are invisible. Before, ^w changed the footer not at all — e, n, N, d, D,
// m, r and ^s appeared nowhere outside the ? overlay, so the whole editing
// feature was undiscoverable from the interface, and ^w itself was taught only
// by the flash you get for pressing e on a locked source.
func (m Model) hints() string {
	var full string
	switch {
	case m.edit == editCarry:
		return m.carryHint()
	case m.edit == editInline:
		// The field is on the row, not in a box with a button, so the footer is
		// the only place that can say how to finish or get out.
		// And which of the two acts it is: a row made to be typed on and a row
		// being renamed look the same once the field is open.
		mode, keys := "-- RENAME --", "↵ stage · esc cancel"
		if m.inlineNewSeq != 0 {
			mode, keys = "-- NEW FOLDER --", "↵ make it · esc cancel"
		}
		return theme.Noted.Render(mode) + "  " +
			theme.Faded.Render(trunc(keys, max(4, m.w-dw(mode)-2)))
	case m.searchMode:
		full = "type to filter · ↵ keeps the results · esc cancel · title: user: url: · - excludes · | ors"
	case m.showResults():
		full = "↑↓ results · ↵ copy pw · → details · c get-cmd · g folder · / edit · esc clear"
	case m.editableHere():
		// The editing keys, on the surface where they work.
		if m.focus == 1 {
			full = "e edit · r rename · n new · d/D delete/forever · m move · ^s write · ?"
		} else {
			full = "r rename · N folder · d/D delete/forever · m move · ^s write · / search · ?"
		}
	case m.focus == 1:
		full = "↑↓ move · ↵ copy pw · → details · c get-cmd · ^b tree · / search · ?"
	default:
		full = "↑↓ move · →/⇥ into · ← collapse · ↵ open folder · ^w edit · / search · q quit"
	}
	return theme.Faded.Render(trunc(full, m.w))
}

// editableHere reports whether the source under the cursor is unlocked for
// writing, which is what decides whether the footer offers the editing keys.
func (m Model) editableHere() bool {
	return !m.detail && m.writeUnlocked(m.writeCandidate())
}

// tooSmall is the one screen guaranteed to be shown on a small terminal, so it
// is the one screen that must not overflow one. lipgloss.Place pads but never
// truncates, so a fixed block ran off both edges at every size below its own —
// and every size below its own is exactly when this is drawn.
func (m Model) tooSmall() string {
	size := theme.Bad.Render(fmt.Sprintf("%d × %d", m.w, m.h)) + theme.Dimmed.Render(" — need ") + theme.Strong.Render("40 × 10")
	lines := []string{
		theme.Brand.Render("harmos"),
		"",
		theme.Strong.Render("Terminal too small"),
		"",
		size,
		"",
		theme.Faded.Render(m.growHint()),
	}
	// Shorter forms rather than a truncated one: what is left has to be the part
	// that says what is wrong and what to do, not the two lines that happened to
	// come first.
	switch {
	case m.h < 3:
		lines = []string{theme.Faded.Render(m.growHint())}
	case m.h < len(lines):
		lines = []string{theme.Strong.Render("Terminal too small"), size, theme.Faded.Render(m.growHint())}
	}
	if len(lines) > m.h {
		lines = lines[:max(1, m.h)]
	}
	for i := range lines {
		lines[i] = trunc(lines[i], max(1, m.w))
	}
	return lipgloss.Place(max(1, m.w), max(1, m.h), lipgloss.Center, lipgloss.Center,
		lipgloss.JoinVertical(lipgloss.Center, lines...))
}

// growHint names the dimension that is actually short. It said "Widen the
// window." on a terminal that was wide enough and too short.
func (m Model) growHint() string {
	switch {
	case m.w < 40 && m.h < 10:
		return "Make the window bigger."
	case m.w < 40:
		return "Widen the window."
	default:
		return "Make the window taller."
	}
}

// changeStyle is how a staged state reads on a row: a colour, and a glyph that
// carries the same meaning without one.
//
// Colour alone is not a signal — it is gone under NO_COLOR, in a mono terminal,
// and for a good share of readers — so every state has a marker. The marker is
// the whole non-colour signal now: deletions used to be struck through as well,
// and a line drawn through the one text you are reading in order to decide is a
// poor trade for a signal already carried twice.
func changeStyle(st edit.State) (lipgloss.Style, string) {
	i := ic()
	switch st {
	case edit.New:
		return theme.Ok, i.plus
	case edit.Modified:
		return theme.Noted, i.pencil
	case edit.Moved:
		return theme.Noted, i.moved
	case edit.Deleted:
		return theme.Bad, i.trash
	case edit.Purged:
		// Same rust — both are deletions, and inventing a second red would say
		// they are unrelated. What separates them is the glyph and the weight,
		// which survive NO_COLOR and a mono terminal, where a colour would not.
		return theme.Bad.Bold(true), i.purge
	}
	return theme.Strong, i.entry
}

// selRowStyle is the selected row, tinted by whatever is staged against it.
//
// The selection owns the line: it renders a plain string, so a nested style does
// not survive and the state has to travel on the row style itself — the state's
// colour as the foreground, over the selection's background. Without this the
// row under the cursor was the one row that did not say what was about to happen
// to it, which is the row the reader is looking at.
//
// Used by all three lists — tree, entries, changes — so the cursor never changes
// what a row means, only which row is current.
func selRowStyle(base lipgloss.Style, st edit.State) lipgloss.Style {
	if st == 0 {
		return base
	}
	s, _ := changeStyle(st)
	return base.Foreground(s.GetForeground())
}

// iconStyleFor is the colour a tree row's icon takes.
//
// The icons of an unlocked source carry the write colour, all the way down. It
// is ambient rather than a badge on one row: the question the tree answers while
// you move around in it is "can I change things here?", and the answer should
// not depend on scrolling back to the source line to check.
//
// It is a named decision rather than an inline condition so it can be tested —
// under `go test` there is no terminal, so lipgloss renders every style as plain
// text and a colour cannot be observed in the output.
func (m Model) iconStyleFor(n *node) lipgloss.Style {
	if m.writeUnlocked(n.source) {
		return theme.Editable
	}
	return theme.Acc
}

// stateBadge is what is staged against a target, in the few cells a panel
// header or a list row can spare: the marker, then the word.
//
// The marker and the colour are what the tree and the entry table already use;
// the word is here because a header has room for it and because a glyph on its
// own, away from a column of its siblings, has nothing to be read against.
// Empty when nothing is staged.
func (m Model) stateBadge(id string) string {
	if id == "" || m.chg.Empty() {
		return ""
	}
	st := m.chg.StateOf(id)
	if st == edit.Unchanged {
		// Not staged itself, but a folder above it may be taking it.
		if with := m.goingWithFolder(id); with != edit.Unchanged {
			style, marker := changeStyle(with)
			return theme.Faded.Render(strings.TrimSpace(marker)+" ") + style.Render(with.String())
		}
		return ""
	}
	style, marker := changeStyle(st)
	return style.Render(strings.TrimSpace(marker) + " " + st.String())
}

// goingWithFolder is the deletion an entry inherits from a folder above it, if
// any — the same question entryLines asks, so a row and the pane showing that
// row cannot disagree about whether it is going.
func (m Model) goingWithFolder(id string) edit.State {
	doomed := m.doomedFolders()
	if len(doomed) == 0 {
		return edit.Unchanged
	}
	group := ""
	for _, e := range m.viewEntries {
		if e.ID == id {
			group = e.GroupID
			break
		}
	}
	if group == "" {
		return edit.Unchanged
	}
	if st := doomed[group]; st != edit.Unchanged {
		return st
	}
	parents := m.folderParents()
	seen := map[string]bool{}
	for p := parents[group]; p != "" && !seen[p]; p = parents[p] {
		seen[p] = true
		if st := doomed[p]; st != edit.Unchanged {
			return st
		}
	}
	return edit.Unchanged
}

// paintRow draws a row's pieces over one background, padding to width with it.
//
// A selected row used to be flattened into a single string and rendered in one
// colour, because a nested style does not survive being handed to an outer
// Render. That made the cursor change what a row looked like it *was*: the
// folder icon, the entry count and the staged marker all turned the selection's
// colour. Each piece keeps its own here, and only the background says which row
// is current.
func paintRow(segs []rowSeg, tail string, w int, back lipgloss.TerminalColor) string {
	var b strings.Builder
	used := 0
	_, selected := back.(lipgloss.AdaptiveColor)
	for _, s := range segs {
		t := trunc(s.text, max(0, w-used))
		if t == "" {
			continue
		}
		used += dw(t)
		st := s.style
		if selected {
			st = theme.OnSelection(st)
		}
		b.WriteString(st.Background(back).Render(t))
	}
	if tail != "" && used < w {
		t := trunc(tail, w-used)
		used += dw(t)
		st := theme.Dimmed
		if selected {
			st = theme.OnSelection(st)
		}
		b.WriteString(st.Background(back).Render(t))
	}
	if used < w {
		b.WriteString(lipgloss.NewStyle().Background(back).Render(strings.Repeat(" ", w-used)))
	}
	return b.String()
}

// detailLinesForScroll is the current entry's detail height, for clamping the
// scroll offset when the terminal changes size.
func (m Model) detailLinesForScroll() []string {
	e := m.selEntry()
	if e == nil {
		return nil
	}
	w, _ := m.detailViewport()
	return m.detailLines(e, w)
}
