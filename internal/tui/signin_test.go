package tui

import (
	"image/color"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/NimbleMarkets/ntcharts/v2/picture"
	"github.com/charmbracelet/x/ansi"

	"github.com/tipii/amptui/internal/backend"
	"github.com/tipii/amptui/internal/config"
	"github.com/tipii/amptui/internal/imgcache"
	"github.com/tipii/amptui/internal/media"
	"github.com/tipii/amptui/internal/player"
	"github.com/tipii/amptui/internal/plex"
	"github.com/tipii/amptui/internal/plextest"
)

// app runs a Model the way Bubble Tea does: every command in its own
// goroutine, its message fed back in.
type app struct {
	t    *testing.T
	m    Model
	msgs chan tea.Msg
}

func newApp(t *testing.T, m Model) *app {
	t.Helper()
	a := &app{t: t, m: m, msgs: make(chan tea.Msg, 1000)}
	a.run(m.Init())
	a.send(tea.WindowSizeMsg{Width: 110, Height: 40})
	return a
}

func (a *app) run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	go func() {
		switch msg := cmd().(type) {
		case nil:
		case tea.BatchMsg:
			for _, c := range msg {
				a.run(c)
			}
		default:
			a.msgs <- msg
		}
	}()
}

func (a *app) send(msg tea.Msg) {
	next, cmd := a.m.Update(msg)
	a.m = next.(Model)
	a.run(cmd)
}

func (a *app) press(keys ...tea.KeyPressMsg) {
	for _, k := range keys {
		a.send(k)
	}
}

// until handles messages until cond holds.
func (a *app) until(what string, cond func() bool) {
	a.t.Helper()
	deadline := time.After(10 * time.Second)
	for !cond() {
		select {
		case msg := <-a.msgs:
			a.send(msg)
		case <-deadline:
			a.t.Fatalf("timed out waiting for %s:\n%s", what, a.screen())
		}
	}
}

func (a *app) shows(s string) func() bool {
	return func() bool { return strings.Contains(a.screen(), s) }
}

func (a *app) screen() string { return ansi.Strip(a.m.View().Content) }

func demoServer(name string) *plextest.Server {
	// The same keys on every server, as on real ones.
	return &plextest.Server{Name: name, ID: name, Cover: color.White, Tracks: []plextest.Track{
		{Key: "30", Title: name + " Song", AlbumKey: "20", Album: name + " Album", ArtistKey: "10", Artist: name + " Artist"},
		{Key: "31", Title: name + " Encore", AlbumKey: "20", Album: name + " Album", ArtistKey: "10", Artist: name + " Artist"},
	}}
}

func serve(t *testing.T, s *plextest.Server) string {
	t.Helper()
	h := httptest.NewServer(s)
	t.Cleanup(h.Close)
	return h.URL
}

func onAccount(t *testing.T, name, addr string) plextest.Resource {
	t.Helper()
	u, err := url.Parse(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	return plextest.Resource{Name: name, Provides: "server", ClientIdentifier: name, AccessToken: plextest.Token,
		Owned: true, Presence: true, PublicAddressMatches: true,
		Connections: []plextest.Connection{{Address: u.Hostname(), Port: port, Local: true}}}
}

// useAccount makes acc the app's plex.tv, and returns the links it opens.
func useAccount(t *testing.T, m *Model, acc *plextest.Account) chan string {
	t.Helper()
	opened := make(chan string, 10)
	old := openBrowser
	openBrowser = func(link string) { opened <- link }
	t.Cleanup(func() { openBrowser = old })
	h := httptest.NewServer(acc)
	t.Cleanup(h.Close)
	m.auth = plex.NewAuth(h.URL)
	m.auth.Poll = 5 * time.Millisecond
	return opened
}

// ownConfig gives the test a config file of its own.
func ownConfig(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Cleanup(func() { imgcache.SetNamespace("") })
}

func connectedTo(t *testing.T, addr string, cfg config.Config, p *player.Player) *app {
	t.Helper()
	cfg.Backend, cfg.ServerURL, cfg.PlexToken = "plex", addr, plextest.Token
	client := backend.New(cfg)
	libs, err := client.MusicLibraries(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	m := New(cfg, client, p, nil, libs, nil)
	imgcache.SetNamespace(m.serverID())
	a := newApp(t, m)
	a.until("the library", func() bool { return a.m.library != nil })
	return a
}

func TestSignIn(t *testing.T) {
	ownConfig(t)
	films := demoServer("Films")
	films.NoMusic = true
	gone := httptest.NewServer(nil)
	gone.Close()
	acc := &plextest.Account{Resources: []plextest.Resource{
		onAccount(t, "Attic", gone.URL), onAccount(t, "Basement", serve(t, demoServer("Basement"))), onAccount(t, "Films", serve(t, films))}}
	m := New(config.Config{}, nil, nil, nil, nil, nil)
	opened := useAccount(t, &m, acc)
	a := newApp(t, m)

	if !strings.Contains(a.screen(), "▶ Sign in with Plex") {
		t.Fatalf("a first run should start on the sign-in:\n%s", a.screen())
	}
	a.press(keyEnter)
	a.until("the link", a.shows("waiting for you"))
	if link := <-opened; !strings.HasPrefix(link, "https://app.plex.tv/auth#?") {
		t.Errorf("opened %s", link)
	}
	acc.Lock()
	acc.SignedIn = true
	acc.Unlock()
	a.until("the servers", a.shows("Choose a server"))

	// Neither a server that can't be reached nor one without music
	// changes anything.
	a.press(keyEnter)
	a.until("the failure", a.shows("Couldn't use Attic"))
	a.press(keyDown, keyDown, keyEnter)
	a.until("no music", a.shows("it has no music library"))
	if a.m.client != nil || a.m.cfg.IsValid() {
		t.Error("connected to a server that isn't any use")
	}

	a.press(keyUp, keyEnter)
	a.until("the library", func() bool { return a.m.library != nil && a.m.serverName != "" })
	if a.m.signIn != nil || a.m.screen != screenBrowser {
		t.Errorf("left on screen %v, modal %v", a.m.screen, a.m.signIn)
	}
	if !strings.Contains(a.screen(), "Basement") {
		t.Errorf("not on Basement:\n%s", a.screen())
	}
	saved, _ := config.Load()
	if saved.Backend != "plex" || saved.ServerURL != a.m.cfg.ServerURL || saved.PlexToken != plextest.Token {
		t.Errorf("saved %q, %q, token %q", saved.Backend, saved.ServerURL, saved.PlexToken)
	}
	if v := a.m.settings.Values(); v.ServerURL != saved.ServerURL || v.Token != saved.PlexToken {
		t.Errorf("settings still show %q, %q", v.ServerURL, v.Token)
	}
}

func TestSignInCancelledOrFailed(t *testing.T) {
	ownConfig(t)
	acc := &plextest.Account{}
	m := New(config.Config{}, nil, nil, nil, nil, nil)
	useAccount(t, &m, acc)
	a := newApp(t, m)
	a.press(keyEnter)
	a.until("the link", a.shows("waiting for you"))
	d := a.m.signIn
	a.press(keyEsc)
	if a.m.signIn != nil || d.ctx.Err() == nil {
		t.Error("still asking plex.tv after esc")
	}
	// An answer that was already on its way changes nothing.
	a.send(signInReachedMsg{of: d, server: plex.Server{Name: "Late", Token: "t"}, route: plex.Route{URL: "http://late"}})
	if a.m.cfg.IsValid() || a.m.client != nil {
		t.Error("a cancelled sign-in went through")
	}

	acc.Lock()
	acc.Expired = true
	acc.Unlock()
	a.press(keyEnter)
	a.until("the expiry", a.shows("expired"))
	acc.Lock()
	acc.Expired, acc.SignedIn = false, true
	acc.Unlock()
	a.press(keyEnter)
	a.until("the empty account", a.shows("has no servers"))
}

func TestSignInModalFits(t *testing.T) {
	m := New(config.Config{}, nil, nil, nil, nil, nil)
	many := make([]plex.Server, 30)
	for i := range many {
		many[i] = plex.Server{Name: strings.Repeat("Long name ", 12) + strconv.Itoa(i), Owner: strings.Repeat("someone ", 12)}
	}
	link := "https://app.plex.tv/auth#?" + strings.Repeat("x", 120)
	for _, size := range [][2]int{{40, 14}, {80, 24}, {200, 60}} {
		next, _ := m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		m = next.(Model)
		for what, d := range map[string]*signInModal{
			"starting": {}, "waiting": {link: link}, "failed": {err: plex.ErrPinExpired},
			"choosing": {servers: many, cursor: 29}, "retrying": {servers: many, cursor: 29, err: plex.ErrPinExpired},
		} {
			m.signIn = d
			box := m.signInModalBox()
			if w, h := lipgloss.Width(box), lipgloss.Height(box); w > size[0] || h > size[1] {
				t.Errorf("%s at %v is %dx%d", what, size, w, h)
			}
			if d.servers != nil && !strings.Contains(ansi.Strip(box), "▶ Long") {
				t.Errorf("%s at %v doesn't show the cursor:\n%s", what, size, ansi.Strip(box))
			}
		}
	}
}

// Moving to another server ends the play on the old one, and nothing of
// it stays: not on screen, not in the queue, and not by a late answer.
func TestSwitchServer(t *testing.T) {
	ownConfig(t)
	p := newTestPlayer(t)
	first, second := demoServer("First"), demoServer("Second")
	second.Cover = color.Black
	a := connectedTo(t, serve(t, first), config.Config{Images: true, DownloadFolder: t.TempDir(), DefaultLibrary: "music"}, p)
	useAccount(t, &a.m, &plextest.Account{SignedIn: true, Resources: []plextest.Resource{onAccount(t, "Second", serve(t, second))}})

	next, cmd := a.m.playTracks(a.m.library.Tracks("20"), 0)
	a.m = next.(Model)
	a.run(cmd)
	a.until("the play being reported", func() bool {
		first.Lock()
		defer first.Unlock()
		return slices.Contains(first.Timeline, "30 playing")
	})
	// Under way on the first server when we leave it: a cover, and a
	// queued download.
	hold := make(chan struct{})
	first.Lock()
	first.HoldArt = hold
	first.Unlock()
	late := make(chan tea.Msg, 1)
	fetch := tagReplies(a.m.conn, fetchArtwork(a.m.client, "10", "grid:10"))
	go func() { late <- fetch() }()
	job := &downloadJob{client: a.m.client, lib: a.m.library, tracks: a.m.library.Tracks("20"), state: downloadQueued}
	a.m.downloadJobs = []*downloadJob{job}

	a.m.settingsReturn, a.m.screen = screenBrowser, screenSettings
	a.m.settings.cursor = slices.IndexFunc(a.m.settings.fields, func(f settingsField) bool { return f.signIn })
	a.press(keyEnter) // one server on the account: nothing to choose
	a.until("the second server's artists", a.shows("Second Artist"))

	if strings.Contains(a.screen(), "First") {
		t.Errorf("the first server is still on screen:\n%s", a.screen())
	}
	if len(a.m.queue) != 0 || a.m.nowPlaying != nil {
		t.Errorf("still queued: %v", a.m.queue)
	}
	a.until("the first server being told it's over", func() bool {
		first.Lock()
		defer first.Unlock()
		return slices.Contains(first.Timeline, "30 stopped")
	})
	second.Lock()
	if len(second.Timeline) != 0 {
		t.Errorf("the second server was told about it: %v", second.Timeline)
	}
	second.Unlock()

	// The late cover is filed under its own server, and not shown here.
	close(hold)
	msg := <-late
	a.m.gridPics = map[string]*picture.Model{}
	a.send(msg)
	if len(a.m.gridPics) != 0 {
		t.Error("the first server's cover is shown on the second")
	}
	if data, _ := imgcache.Get("grid/10", 0, 0); data != nil {
		fromSecond, err := a.m.client.FetchImage(t.Context(), a.m.client.ArtworkURL("10"))
		if err != nil || string(data) != string(fromSecond) {
			t.Error("the first server's cover is cached as the second's")
		}
	}

	// The download carries on from where it was asked for.
	if len(a.m.downloadJobs) != 1 {
		t.Fatal("the queued download is gone")
	}
	asked := func() int { // mpv played the same file, so count
		first.Lock()
		defer first.Unlock()
		return first.Requests["/library/parts/30/file.wav"]
	}
	started, _ := a.m.startNextDownloadJob()
	before := asked()
	res := started.downloadTickCmd(job)().(downloadTickMsg)
	if res.err != nil || !strings.Contains(res.res.Path, "First") || asked() == before {
		t.Errorf("downloaded %q (from the first server: %v), %v", res.res.Path, asked() > before, res.err)
	}
}

// A server typed in settings is only switched to on the way out. Saved
// field by field, the new address would get the old token in between.
func TestTypedServerSwitchesOnLeavingSettings(t *testing.T) {
	ownConfig(t)
	first, second := demoServer("First"), demoServer("Second")
	a := connectedTo(t, serve(t, first), config.Config{}, nil)
	a.press(tea.KeyPressMsg{Code: ',', Text: ","})
	a.m.settings.cursor = settingsFieldIndex(t, a.m, "Server URL")
	addr := serve(t, second)
	a.press(keyEnter, tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	for _, r := range addr {
		a.press(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	a.press(keyEnter)
	if !strings.Contains(a.screen(), "leaving settings connects to the new server") {
		t.Errorf("nothing said about the new server:\n%s", a.screen())
	}
	if id := a.m.serverID(); strings.Contains(id, addr) || a.m.conn != 0 {
		t.Errorf("switched while still typing: %s", id)
	}
	a.press(keyEsc)
	a.until("the second library", func() bool {
		return a.m.serverName == "Second" && a.m.library != nil && a.m.library.Tracks("20")[0].Title == "Second Song"
	})
	if a.m.screen != screenBrowser || !strings.Contains(a.m.serverID(), addr) {
		t.Errorf("on screen %v, server %s", a.m.screen, a.m.serverID())
	}
}

// Signing in to the connection already in use doesn't stop the music.
func TestSignInAgainKeepsPlaying(t *testing.T) {
	ownConfig(t)
	addr := serve(t, demoServer("Same"))
	a := connectedTo(t, addr, config.Config{}, nil)
	a.m.queue = []media.Track{{RatingKey: "30"}}
	d := &signInModal{cancel: func() {}}
	a.m.signIn = d
	a.send(signInReachedMsg{of: d, server: plex.Server{Name: "Same", Token: plextest.Token}, route: plex.Route{URL: addr}})
	if a.m.conn != 0 || len(a.m.queue) != 1 || a.m.signIn != nil {
		t.Errorf("started over: conn %d, queue %v", a.m.conn, a.m.queue)
	}
}

// Changing something else in settings isn't another server, even when the
// config never said which backend (saving spells out "plex").
func TestOtherSettingsKeepTheConnection(t *testing.T) {
	ownConfig(t)
	cfg := config.Config{ServerURL: "https://x", PlexToken: "t"}
	m := New(cfg, plex.New("https://x", "t"), nil, nil, nil, nil)
	m = press(m, tea.KeyPressMsg{Code: ',', Text: ","})
	m.settings.cursor = settingsFieldIndex(t, m, "Default library")
	for _, k := range []tea.KeyPressMsg{keyEnter, {Code: 'x', Text: "x"}, keyEnter, keyEsc} {
		m = press(m, k)
	}
	if m.cfg.DefaultLibrary != "x" || m.cfg.Backend != "plex" {
		t.Fatalf("the edit wasn't saved: %+v", m.cfg)
	}
	if m.conn != 0 {
		t.Error("reconnected over an unrelated setting")
	}
}
