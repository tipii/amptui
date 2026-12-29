package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	goruntime "runtime"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/tipii/amptui/internal/config"
	"github.com/tipii/amptui/internal/detach"
	"github.com/tipii/amptui/internal/plex"
	"github.com/tipii/amptui/internal/textutil"
)

// signInModal is "Sign in with Plex": it goes from a link to open, to a
// list of servers, to a connection. Nothing is changed until a server has
// taken the new token. The Model holds it by pointer, and the answers it
// waits for carry that pointer, so one that was closed gets none.
type signInModal struct {
	ctx     context.Context
	cancel  context.CancelFunc
	link    string // empty until plex.tv has given one
	copied  bool
	servers []plex.Server // empty until signed in
	cursor  int
	trying  bool // connecting to the server under the cursor
	err     error
}

type (
	signInPinMsg struct {
		of  *signInModal
		pin plex.Pin
		err error
	}
	signInServersMsg struct {
		of      *signInModal
		servers []plex.Server
		err     error
	}
	signInReachedMsg struct {
		of     *signInModal
		server plex.Server
		route  plex.Route
		err    error
	}
)

func (m Model) openSignIn() (Model, tea.Cmd) {
	d := &signInModal{}
	d.ctx, d.cancel = context.WithCancel(context.Background())
	m.signIn = d
	auth := m.auth
	return m, func() tea.Msg {
		pin, err := auth.NewPin(d.ctx)
		return signInPinMsg{d, pin, err}
	}
}

func (m Model) closeSignIn() Model {
	m.signIn.cancel()
	m.signIn = nil
	return m
}

// applyPin opens the sign-in page and waits for it to be used.
func (m Model) applyPin(msg signInPinMsg) (Model, tea.Cmd) {
	d := msg.of
	if m.signIn != d {
		return m, nil
	}
	if d.err = msg.err; d.err != nil {
		return m, nil
	}
	d.link = msg.pin.URL()
	auth := m.auth
	return m, tea.Batch(browse(d.link), func() tea.Msg {
		token, err := auth.Wait(d.ctx, msg.pin)
		if err != nil {
			return signInServersMsg{of: d, err: err}
		}
		servers, err := auth.Servers(d.ctx, token)
		if err == nil && len(servers) == 0 {
			err = errors.New("this Plex account has no servers")
		}
		return signInServersMsg{d, servers, err}
	})
}

func (m Model) applySignInServers(msg signInServersMsg) (Model, tea.Cmd) {
	d := msg.of
	if m.signIn != d {
		return m, nil
	}
	d.servers, d.err = msg.servers, msg.err
	if len(d.servers) == 1 {
		return m, d.try()
	}
	return m, nil
}

// try connects to the server under the cursor, and checks there's music
// on it: an account also lists the servers friends share, often for their
// films only.
func (d *signInModal) try() tea.Cmd {
	d.trying, d.err = true, nil
	s := d.servers[d.cursor]
	return func() tea.Msg {
		route, err := s.Reach(d.ctx)
		if err == nil {
			libs, lerr := plex.New(route.URL, s.Token).MusicLibraries(d.ctx)
			if err = lerr; err == nil && len(libs) == 0 {
				err = errors.New("it has no music library")
			}
		}
		return signInReachedMsg{d, s, route, err}
	}
}

func (m Model) applyReached(msg signInReachedMsg) (Model, tea.Cmd) {
	d := msg.of
	if m.signIn != d {
		return m, nil
	}
	d.trying = false
	if d.err = msg.err; d.err != nil {
		return m, nil // the list is still there, to try again or another
	}
	m = m.closeSignIn()
	m.cfg.Backend = "plex"
	m.cfg.ServerURL, m.cfg.PlexToken = config.NormalizeServerURL(msg.route.URL), msg.server.Token
	m.settings = m.settings.reseed(m.cfg)
	if err := m.cfg.Save(); err != nil {
		// Connected all the same; stay on settings, which says what's wrong.
		m.settings.MarkSaved(err)
	} else if m.screen == screenSettings {
		m.screen = m.settingsReturn
	}
	switch {
	case m.cfg.ServerFromEnv():
		m.setDownloadStatus("AMPTUI_* variables set the server too, and win at the next launch")
	case msg.route.Relay:
		m.setDownloadStatus("connected through Plex's relay, which limits bandwidth")
	}
	if m.client != nil && !m.connectionPending() && len(m.libs) > 0 {
		return m, nil // the very connection in use: keep playing
	}
	return m.connect()
}

// routeSignInKey handles a key while the modal is open.
func (m Model) routeSignInKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k, d := m.keymap, m.signIn
	switch {
	case key.Matches(msg, k.Quit):
		return m, tea.Quit
	case key.Matches(msg, k.InputBack):
		return m.closeSignIn(), nil
	case d.trying:
	case len(d.servers) > 0:
		switch {
		case key.Matches(msg, k.Up):
			d.cursor = max(d.cursor-1, 0)
		case key.Matches(msg, k.Down):
			d.cursor = min(d.cursor+1, len(d.servers)-1)
		case key.Matches(msg, k.InputEnter):
			return m, d.try()
		}
	case d.err != nil:
		if key.Matches(msg, k.InputEnter) {
			return m.closeSignIn().openSignIn()
		}
	case d.link != "":
		switch {
		case key.Matches(msg, k.InputEnter):
			return m, browse(d.link)
		case msg.String() == "c":
			d.copied = true
			return m, tea.SetClipboard(d.link)
		}
	}
	return m, nil
}

// signInModalW is the widest the modal gets.
const signInModalW = 76

func (m Model) signInModalBox() string {
	d := m.signIn
	w := max(min(signInModalW, m.width-4), 20)
	inner := w - 4
	room := max(m.height-7, 1) // lines besides the frame, title, note and gaps
	title, note := "Sign in with Plex", "esc cancel"
	var lines []string
	text := func(style lipgloss.Style, s string) {
		lines = append(lines, strings.Split(style.Render(ansi.Wrap(s, inner, "")), "\n")...)
	}
	switch {
	case len(d.servers) > 0:
		title, note = "Choose a server", "enter connect · esc cancel"
		var problem []string
		switch {
		case d.trying:
			note = "connecting… · esc cancel"
		case d.err != nil:
			text(errStyle, fmt.Sprintf("Couldn't use %s: %v", textutil.SafeText(d.servers[d.cursor].Name), d.err))
			problem, lines = append([]string{""}, lines...), nil
		}
		// The rows around the cursor that fit above what went wrong.
		show := min(max(room-len(problem), 1), len(d.servers))
		from := min(max(d.cursor-show/2, 0), len(d.servers)-show)
		for i := from; i < from+show; i++ {
			lines = append(lines, d.serverLine(i, inner))
		}
		lines = append(lines, problem...)
	case d.err != nil:
		note = "enter try again · esc close"
		text(errStyle, "Couldn't sign in: "+d.err.Error())
	case d.link == "":
		text(helpStyle, "asking plex.tv for a link…")
	default:
		note = "enter open again · c copy link · esc cancel"
		if d.copied {
			note = "enter open again · link copied · esc cancel"
		}
		text(lipgloss.NewStyle(), "Sign in on the page that opened in your browser. If none did, open this link, on any device:")
		lines = append(lines, "")
		for _, l := range strings.Split(ansi.Hardwrap(d.link, inner, false), "\n") {
			lines = append(lines, lipgloss.NewStyle().Foreground(theme.Accent).Hyperlink(d.link).Render(l))
		}
		lines = append(lines, "", helpStyle.Render("waiting for you to sign in…"))
	}
	lines = lines[:min(len(lines), room)]
	lines = append([]string{headerStyle.Render(title), ""}, lines...)
	lines = append(lines, "", helpStyle.Render(ansi.Truncate(note, inner, "…")))
	return modalStyle.Width(w).Render(strings.Join(lines, "\n"))
}

// serverLine is one server in the list, w wide: its name, whose it is if
// it's shared, and whether plex.tv has lost sight of it.
func (d *signInModal) serverLine(i, w int) string {
	s := d.servers[i]
	extra := ""
	if s.Owner != "" {
		extra += "  shared by " + textutil.SafeText(s.Owner)
	}
	if !s.Online {
		extra += "  offline"
	}
	extra = ansi.Truncate(extra, max(w/2, 1), "…")
	name := ansi.Truncate(textutil.SafeText(s.Name), max(w-2-lipgloss.Width(extra), 1), "…")
	if i == d.cursor {
		return npStyle.Render("▶ ") + headerStyle.Render(name) + helpStyle.Render(extra)
	}
	return "  " + name + helpStyle.Render(extra)
}

func browse(link string) tea.Cmd {
	return func() tea.Msg { openBrowser(link); return nil }
}

// openBrowser opens link if there's a browser to open it with. The link is
// on screen too, so nothing is said when there isn't. A variable so tests
// don't open one.
var openBrowser = func(link string) {
	var cmd *exec.Cmd
	switch goruntime.GOOS {
	case "darwin":
		cmd = exec.Command("open", link)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", link)
	default:
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return // over SSH, say: xdg-open would look for a text browser
		}
		cmd = exec.Command("xdg-open", link)
	}
	_ = detach.Command(cmd).Run()
}
