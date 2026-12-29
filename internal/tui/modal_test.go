package tui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"

	"github.com/tipii/amptui/internal/config"
	"github.com/tipii/amptui/internal/library"
	"github.com/tipii/amptui/internal/media"
	"github.com/tipii/amptui/internal/plex"
)

// TestMain redirects $XDG_CONFIG_HOME, $XDG_CACHE_HOME and
// $XDG_STATE_HOME to per-run temp directories so any test that ends up
// calling config.Save(), library.Save() or SaveSession() can NEVER
// clobber the user's real config, cache or session file.
func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "amptui-test-*")
	if err != nil {
		panic(err)
	}
	for _, d := range []string{"config", "cache", "state"} {
		_ = os.MkdirAll(filepath.Join(tmp, d), 0o755)
	}
	_ = os.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, "config"))
	_ = os.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, "cache"))
	_ = os.Setenv("XDG_STATE_HOME", filepath.Join(tmp, "state"))
	code := m.Run()
	_ = os.RemoveAll(tmp)
	os.Exit(code)
}

// newQueueModel builds a realistic model: a sized browser list in the
// background and the queue modal open on top.
func newQueueModel(t *testing.T) Model {
	t.Helper()

	libs := []media.MusicLibrary{
		{Key: "1", Title: "Music"},
		{Key: "2", Title: "Soundtracks"},
		{Key: "3", Title: "Podcasts"},
	}
	m := New(config.Config{ServerURL: "https://x", PlexToken: "t"}, nil, nil, nil, libs, nil)
	// Default screen is now dashboard; flip to browser so tests that
	// assert browser content show through under modals can find it.
	m.screen = screenBrowser

	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)

	m.queue = []media.Track{
		{Title: "I'm a Ram", Artist: "Al Green", Album: "Gets Next to You", Duration: 3 * time.Minute},
		{Title: "Tired of Being Alone", Artist: "Al Green", Album: "Gets Next to You", Duration: 162 * time.Second},
		{Title: "Driving Wheel", Artist: "Al Green", Album: "Gets Next to You", Duration: 200 * time.Second},
	}
	m.queueIdx = 1
	m.nowPlaying = &media.Track{Title: "Tired of Being Alone", Artist: "Al Green"}
	m.openQueue()
	return m
}

func TestQueueModalRenders(t *testing.T) {
	m := newQueueModel(t)
	out := m.View().Content

	if !strings.Contains(out, "╭") || !strings.Contains(out, "╰") {
		t.Errorf("expected a rounded border in the modal view")
	}
	if !strings.Contains(out, "Queue · 3 tracks") {
		t.Errorf("expected the modal title in the view")
	}
	// The browser list should still be visible behind the modal.
	if !strings.Contains(out, "Soundtracks") {
		t.Errorf("expected the background browser list to show through the overlay")
	}
	// Visual check: run `go test -run TestQueueModalRenders -v` to eyeball it.
	t.Log("\n" + out)
}

func TestQueueModalEmpty(t *testing.T) {
	m := newQueueModel(t)
	m.queue = nil
	m.nowPlaying = nil
	m.rebuildQueueList()

	out := m.View().Content
	if !strings.Contains(out, "queue is empty") {
		t.Errorf("expected empty-queue hint in the view")
	}
}

func TestHelpModalRenders(t *testing.T) {
	m := newQueueModel(t)
	m.showQueue = false
	m.showHelp = true

	out := m.View().Content
	if !strings.Contains(out, "Keybindings") {
		t.Errorf("expected the help modal title in the view")
	}
	// The help modal is wide (it's mostly text), so check the screen
	// behind it via the title bar above it rather than a list row.
	if !strings.Contains(out, "amptui") {
		t.Errorf("expected the background screen to show around the overlay")
	}
	t.Log("\n" + out)
}

// TestMoveQueueItem covers reordering the currently-playing track.
func TestMoveQueueItem(t *testing.T) {
	m := newQueueModel(t)
	// queue = [I'm a Ram, Tired of Being Alone, Driving Wheel]; idx 1 plays.
	m.queueList.Select(1)
	m.moveQueueItem(1)

	if got := m.queue[2].Title; got != "Tired of Being Alone" {
		t.Errorf("moved track should be at idx 2, got %q", got)
	}
	if m.queueIdx != 2 {
		t.Errorf("queueIdx must follow the playing track, got %d", m.queueIdx)
	}
}

// TestSearchModalRenders verifies the search modal composites with a
// non-empty result list, including the kind filter bar and the cursor row.
func TestSearchModalRenders(t *testing.T) {
	m := newQueueModel(t)
	m.showQueue = false

	// Inject a small in-memory library, open the modal, and seed a query.
	m.library = &library.Library{Entries: []library.Entry{
		{Kind: library.KindArtist, Title: "Al Green", RatingKey: "ar1"},
		{Kind: library.KindAlbum, Title: "Gets Next to You", RatingKey: "al1", Artist: "Al Green"},
		{Kind: library.KindTrack, Title: "I'm a Ram", RatingKey: "t1", Album: "Gets Next to You", Artist: "Al Green"},
	}}
	m.librarySyncing = false
	var openCmd tea.Cmd
	m.search, openCmd = m.search.Open()
	_ = openCmd
	m.search.input.SetValue("al green")
	m.search.RunQuery(m.library)

	out := m.View().Content
	if !strings.Contains(out, "Search") {
		t.Errorf("expected search modal title in the view")
	}
	if !strings.Contains(out, "[All]") {
		t.Errorf("expected filter bar with [All] highlighted")
	}
	if !strings.Contains(out, "Al Green") {
		t.Errorf("expected the Al Green artist row in the results")
	}
	if !strings.Contains(out, "Soundtracks") {
		t.Errorf("expected the background browser list to show through")
	}
	t.Log("\n" + out)
}

// TestSettingsScreenRenders verifies the settings page shows server info
// (URL, masked token, default library) and library cache stats.
func TestSettingsScreenRenders(t *testing.T) {
	libs := []media.MusicLibrary{{Key: "1", Title: "Music", UUID: "uuid-test"}}
	cfg := config.Config{
		ServerURL:      "https://plex.example.dev",
		PlexToken:      "abcdef1234567890wxyz",
		DefaultLibrary: "Music",
	}
	m := New(cfg, nil, nil, nil, libs, nil)
	// Tall enough for the whole page; the short-terminal case is
	// TestSettingsScrollsToKeepChromeVisible.
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 80})
	m = updated.(Model)
	m.library = &library.Library{
		SchemaVersion: library.CacheSchemaVersion,
		SectionUUID:   "uuid-test",
		SyncedAt:      time.Now().Add(-3 * time.Minute),
		Entries: []library.Entry{
			{Kind: library.KindArtist, Title: "Al Green", RatingKey: "ar1"},
			{Kind: library.KindAlbum, Title: "Gets Next to You", RatingKey: "al1"},
			{Kind: library.KindTrack, Title: "I'm a Ram", RatingKey: "t1"},
		},
	}
	m.librarySyncing = false
	m.screen = screenSettings

	out := m.View().Content
	for _, want := range []string{
		"Settings",
		"https://plex.example.dev",
		"Token",        // password field label (value masked)
		"Music",        // default library value
		"1 artists",    // entry breakdown in cache stats
		"Artists view", // compact row label for the default view
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in settings view", want)
		}
	}
	t.Log("\n" + out)
}

// settingsScreen renders just the settings body for a given config.
func settingsScreen(t *testing.T, cfg config.Config) string {
	t.Helper()
	libs := []media.MusicLibrary{{Key: "1", Title: "Music"}}
	m := New(cfg, nil, nil, nil, libs, nil)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(Model)
	m.librarySyncing = false
	m.screen = screenSettings
	return m.View().Content
}

// TestSettingsBackendFieldVisibility verifies the credential fields shown
// track the selected backend: Plex shows the token field and hides the
// Jellyfin user/pass, and vice versa.
func TestSettingsBackendFieldVisibility(t *testing.T) {
	plex := settingsScreen(t, config.Config{Backend: "plex", ServerURL: "https://x", PlexToken: "t"})
	if !strings.Contains(plex, "Token") {
		t.Error("plex backend should show the Token field")
	}
	if strings.Contains(plex, "Username") || strings.Contains(plex, "Password") {
		t.Error("plex backend should hide the Jellyfin credential fields")
	}

	jelly := settingsScreen(t, config.Config{Backend: "jellyfin", ServerURL: "https://x", JellyfinUsername: "u", JellyfinPassword: "p"})
	if !strings.Contains(jelly, "Username") || !strings.Contains(jelly, "Password") {
		t.Error("jellyfin backend should show the username/password fields")
	}
	if strings.Contains(jelly, "Token") {
		t.Error("jellyfin backend should hide the Token field")
	}
}

// TestSettingsNavSkipsHiddenFields confirms Down from the visible Plex
// token jumps over the hidden Jellyfin fields to Default library.
func TestSettingsNavSkipsHiddenFields(t *testing.T) {
	libs := []media.MusicLibrary{{Key: "1", Title: "Music"}}
	m := New(config.Config{Backend: "plex", ServerURL: "https://x", PlexToken: "t"}, nil, nil, nil, libs, nil)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(Model)
	m.screen = screenSettings

	m.settings.cursor = settingsFieldIndex(t, m, "Token (Plex)")
	upd, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m = upd.(Model)
	if got, want := m.settings.cursor, settingsFieldIndex(t, m, "Default library"); got != want {
		t.Errorf("Down from Token should skip hidden Jellyfin fields to Default library (%d), got %d", want, got)
	}
}

// settingsFieldIndex returns the index of the settings field whose
// rendered view contains title. Lets tests target a field by name so they
// don't break when fields are reordered or added.
func settingsFieldIndex(t *testing.T, m Model, title string) int {
	t.Helper()
	for i, f := range m.settings.fields {
		if strings.Contains(f.field.View(), title) {
			return i
		}
	}
	t.Fatalf("no settings field with title %q", title)
	return -1
}

// TestSettingsSelectEdit drives j/k inside an open Select to confirm the
// per-field edit-mode navigation actually toggles the bound value.
func TestSettingsSelectEdit(t *testing.T) {
	libs := []media.MusicLibrary{{Key: "1", Title: "Music"}}
	cfg := config.Config{
		ServerURL:         "https://x",
		PlexToken:         "abcd",
		DefaultViewArtist: "list",
	}
	m := New(cfg, nil, nil, nil, libs, nil)
	// Bootstrap: window size + flush all fields' Init cmds via
	// forwardToAllSettingsFields (which Update does for non-key msgs).
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(Model)

	// Run each field's Init cmd through Update so updateFieldMsg fires.
	for _, f := range m.settings.fields {
		if c := f.field.Init(); c != nil {
			if msg := c(); msg != nil {
				upd, _ := m.Update(msg)
				m = upd.(Model)
			}
		}
	}

	// Enter settings, move cursor to the "Default view (Artists)" field,
	// press enter to edit.
	m.screen = screenSettings
	m.settings.cursor = settingsFieldIndex(t, m, "Default view (Artists)")
	upd, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = upd.(Model)
	if !m.settings.editing {
		t.Fatal("expected to be in edit mode after enter")
	}

	// Press 'j' to move to the next option ("grid").
	upd, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m = upd.(Model)

	// Press enter to commit + exit edit mode.
	upd, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = upd.(Model)
	if m.settings.editing {
		t.Errorf("expected edit mode to exit after enter")
	}
	if got := m.cfg.DefaultViewArtist; got != "grid" {
		t.Errorf("DefaultViewArtist should be 'grid', got %q", got)
	}
	if !m.gridArtists {
		t.Errorf("gridArtists should be true after committing 'grid'")
	}
}

// TestSettingsIncompleteServerKeepsConnection: picking another backend
// without its credentials leaves the running client alone, and says so.
func TestSettingsIncompleteServerKeepsConnection(t *testing.T) {
	libs := []media.MusicLibrary{{Key: "1", Title: "Music"}}
	cfg := config.Config{Backend: "plex", ServerURL: "https://x", PlexToken: "t"}
	// A non-nil client makes this a re-edit (not first-time setup).
	m := New(cfg, plex.New("https://x", "t"), nil, nil, libs, nil)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(Model)
	for _, f := range m.settings.fields {
		if c := f.field.Init(); c != nil {
			if msg := c(); msg != nil {
				upd, _ := m.Update(msg)
				m = upd.(Model)
			}
		}
	}

	// Edit the Backend select: plex → jellyfin, then commit.
	m.screen = screenSettings
	m.settings.cursor = settingsFieldIndex(t, m, "Backend")
	upd, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = upd.(Model)
	upd, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m = upd.(Model)
	upd, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = upd.(Model)

	if m.cfg.Backend != "jellyfin" {
		t.Fatalf("backend should be jellyfin after commit, got %q", m.cfg.Backend)
	}
	if !strings.Contains(m.View().Content, "still connected to the previous server") {
		t.Error("settings should say the new server isn't in use")
	}
	client := m.client
	upd, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m = upd.(Model); m.client != client || m.serverID() != "plex|https://x" {
		t.Errorf("left for a server without credentials: %s", m.serverID())
	}
}

// TestDownloadKeyWithoutFolderHints verifies pressing `d` while no
// download folder is configured doesn't crash — it just flashes a hint
// in the footer status.
func TestDownloadKeyWithoutFolderHints(t *testing.T) {
	libs := []media.MusicLibrary{{Key: "1", Title: "Music"}}
	cfg := config.Config{ServerURL: "https://x", PlexToken: "t"} // no DownloadFolder
	m := New(cfg, plex.New("https://x", "t"), nil, nil, libs, nil)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(Model)
	m.screen = screenBrowser

	upd, _ := m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	m = upd.(Model)
	if !strings.Contains(m.downloadStatus, "download folder") {
		t.Errorf("expected the folder-hint status, got %q", m.downloadStatus)
	}
	if !m.downloadErr {
		t.Error("hint should be flagged as an error so it renders dimmed/error")
	}
	if len(m.downloadJobs) != 0 {
		t.Error("no download job should be enqueued when the key is a no-op")
	}
}

// TestDownloadQueueDrainsAllJobs hand-enqueues two jobs (one single,
// one two-track) and drives the cmd loop until the worker idles, then
// asserts every job ended in downloadDone with the right counts and the
// files actually landed on disk in the expected layout.
func TestDownloadQueueDrainsAllJobs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/flac")
		_, _ = w.Write([]byte("fake"))
	}))
	defer srv.Close()
	root := t.TempDir()

	libs := []media.MusicLibrary{{Key: "1", Title: "Music"}}
	cfg := config.Config{ServerURL: srv.URL, PlexToken: "t", DownloadFolder: root}
	m := New(cfg, plex.New(srv.URL, "t"), nil, nil, libs, nil)
	upd, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = upd.(Model)

	// Two jobs, second has two tracks so the within-job tick loop is also
	// exercised. PartKey is what plex.StreamURL appends to the base URL.
	m.nextDownloadJobID++
	m.downloadJobs = append(m.downloadJobs, &downloadJob{
		id: m.nextDownloadJobID, label: "A", state: downloadQueued, client: m.client,
		tracks: []media.Track{{Title: "a1", Artist: "X", Album: "A", Index: 1, PartKey: "/p/1"}},
	})
	m.nextDownloadJobID++
	m.downloadJobs = append(m.downloadJobs, &downloadJob{
		id: m.nextDownloadJobID, label: "B", state: downloadQueued, client: m.client,
		tracks: []media.Track{
			{Title: "b1", Artist: "Y", Album: "B", Index: 1, PartKey: "/p/2"},
			{Title: "b2", Artist: "Y", Album: "B", Index: 2, PartKey: "/p/3"},
		},
	})

	// Kick the worker and drain every downstream cmd until none remain.
	m, cmd := m.startNextDownloadJob()
	m = drainDownloadCmds(t, m, cmd)

	for i, j := range m.downloadJobs {
		if j.state != downloadDone {
			t.Errorf("job %d (%s) state = %v, want downloadDone", i, j.label, j.state)
		}
	}
	if got := m.downloadJobs[0].written; got != 1 {
		t.Errorf("job A written = %d, want 1", got)
	}
	if got := m.downloadJobs[1].written; got != 2 {
		t.Errorf("job B written = %d, want 2", got)
	}
	// Files should be at <root>/<artist>/<album>/<NN Title>.flac.
	for _, p := range []string{
		filepath.Join(root, "X", "A", "01 a1.flac"),
		filepath.Join(root, "Y", "B", "01 b1.flac"),
		filepath.Join(root, "Y", "B", "02 b2.flac"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("expected %s to exist: %v", p, err)
		}
	}
}

// drainDownloadCmds runs cmd and everything it produces until the worker
// settles, the way the Bubble Tea runtime would: a batch fans out into
// its members and every resulting message goes back through Update.
//
// The one departure is the progress poll, which is folded in but not
// rearmed — it's a wall-clock timer, so letting it reschedule would run
// the drain in real time for no extra coverage. What it does with the
// bytes it reads is covered by the tests in download_test.go.
func drainDownloadCmds(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	queue := []tea.Cmd{cmd}
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		switch msg := c().(type) {
		case tea.BatchMsg:
			queue = append(queue, msg...)
		case downloadPollMsg:
			next, _ := m.Update(msg)
			m = next.(Model)
		default:
			next, ncmd := m.Update(msg)
			m = next.(Model)
			queue = append(queue, ncmd)
		}
	}
	return m
}

// TestDownloadHintForUnsupportedSelection confirms pressing `d` while
// the cursor is on a non-downloadable row (here: the libraries level)
// flashes "press d on a track or album" rather than silently doing
// nothing.
func TestDownloadHintForUnsupportedSelection(t *testing.T) {
	libs := []media.MusicLibrary{{Key: "1", Title: "Music"}}
	cfg := config.Config{
		ServerURL:      "https://x",
		PlexToken:      "t",
		DownloadFolder: t.TempDir(),
	}
	m := New(cfg, plex.New("https://x", "t"), nil, nil, libs, nil)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(Model)
	m.screen = screenBrowser // cursor on a libraryItem

	upd, _ := m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	m = upd.(Model)
	if !strings.Contains(m.downloadStatus, "track or album") {
		t.Errorf("expected the unsupported-selection hint, got %q", m.downloadStatus)
	}
}

// TestSelectStandaloneResponds probes huh.Select directly to confirm it
// reacts to j/k navigation when used as a standalone field (no Form).
func TestSelectStandaloneResponds(t *testing.T) {
	var v string = "list"
	field := huh.NewSelect[string]().
		Options(huh.NewOption("list", "list"), huh.NewOption("grid", "grid")).
		Value(&v).WithKeyMap(huh.NewDefaultKeyMap())
	sel := field.(*huh.Select[string])
	// Init + flush
	if cmd := sel.Init(); cmd != nil {
		if msg := cmd(); msg != nil {
			updated, _ := sel.Update(msg)
			if f, ok := updated.(*huh.Select[string]); ok {
				sel = f
			}
		}
	}
	_ = sel.Focus()
	t.Logf("before j: v=%q", v)
	upd, _ := sel.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	if f, ok := upd.(*huh.Select[string]); ok {
		sel = f
	}
	t.Logf("after j:  v=%q", v)
	// Try pressing enter to commit
	upd, _ = sel.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if f, ok := upd.(*huh.Select[string]); ok {
		sel = f
	}
	_ = sel.Blur()
	t.Logf("after enter+blur: v=%q", v)
}

// TestStatusBarSyncingIndicator verifies the right-aligned syncing
// indicator appears in the footer while the library loader is running.
func TestStatusBarSyncingIndicator(t *testing.T) {
	m := newQueueModel(t)
	m.showQueue = false
	m.librarySyncing = true

	out := m.View().Content
	if !strings.Contains(out, "syncing library") {
		t.Errorf("expected 'syncing library' indicator in the footer")
	}
	t.Log("\n" + out)
}

// TestArtistGridRenders verifies that toggling grid view at the Artists
// level produces a multi-column layout and highlights the cursor cell.
// TestVisibleItemsWindowsGrid confirms the grid only reports the
// on-screen window (plus a one-row margin), not the whole level — the
// basis for lazy artwork loading.
func TestVisibleItemsWindowsGrid(t *testing.T) {
	libs := []media.MusicLibrary{{Key: "1", Title: "Music"}}
	m := New(config.Config{ServerURL: "https://x", PlexToken: "t"}, nil, nil, nil, libs, nil)
	m.screen = screenBrowser
	// Short terminal so only a couple of card rows fit.
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)

	items := make([]list.Item, 200)
	for i := range items {
		items[i] = artistItem{artist: library.Artist{
			RatingKey: fmt.Sprintf("ar%d", i),
			Title:     fmt.Sprintf("Artist %d", i),
		}}
	}
	m.applyItems(levelArtists, items)
	m.toggleGrid()

	vis := m.visibleItems()
	if len(vis) == 0 {
		t.Fatal("expected some visible items")
	}
	if len(vis) >= len(items) {
		t.Errorf("visibleItems should window the grid; got %d of %d", len(vis), len(items))
	}
	// The first card must be in the initial window.
	if first, ok := vis[0].(artistItem); !ok || first.artist.RatingKey != "ar0" {
		t.Errorf("expected window to start at ar0, got %#v", vis[0])
	}
}

func TestArtistGridRenders(t *testing.T) {
	libs := []media.MusicLibrary{{Key: "1", Title: "Music"}}
	m := New(config.Config{ServerURL: "https://x", PlexToken: "t"}, nil, nil, nil, libs, nil)
	m.screen = screenBrowser // default is dashboard; this test renders the browser
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)

	// Populate the artists level as if a sync had completed (with counts so
	// we exercise the two-line card render).
	items := []list.Item{
		artistItem{artist: library.Artist{RatingKey: "ar1", Title: "Al Green", AlbumCount: 5, TrackCount: 72}},
		artistItem{artist: library.Artist{RatingKey: "ar2", Title: "Led Zeppelin", AlbumCount: 9, TrackCount: 81}},
		artistItem{artist: library.Artist{RatingKey: "ar3", Title: "Pink Floyd", AlbumCount: 14, TrackCount: 165}},
		artistItem{artist: library.Artist{RatingKey: "ar4", Title: "Radiohead", AlbumCount: 9, TrackCount: 102}},
		artistItem{artist: library.Artist{RatingKey: "ar5", Title: "The Beatles", AlbumCount: 13, TrackCount: 213}},
		artistItem{artist: library.Artist{RatingKey: "ar6", Title: "Mac DeMarco", AlbumCount: 4, TrackCount: 55}},
		artistItem{artist: library.Artist{RatingKey: "ar7", Title: "Arctic Monkeys", AlbumCount: 7, TrackCount: 85}},
	}
	m.applyItems(levelArtists, items)
	m.toggleGrid()
	if !m.currentGridView() {
		t.Fatal("toggleGrid did not enable grid view")
	}

	out := m.View().Content
	// 110 / 25 (cellWidth + gap) = 4 columns. Expect at least two artists on
	// the same line — assert by checking they share a line.
	lines := strings.Split(out, "\n")
	found := false
	for _, line := range lines {
		if strings.Contains(line, "Al Green") && strings.Contains(line, "Led Zeppelin") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected Al Green and Led Zeppelin to share a row in grid view")
	}
	t.Log("\n" + out)
}

// TestDashboardRenders covers the home screen showing its sections while
// they load: no background fetch resolves in this test.
func TestDashboardRenders(t *testing.T) {
	libs := []media.MusicLibrary{{Key: "1", Title: "Music"}}
	cfg := config.Config{ServerURL: "https://x", PlexToken: "t", Home: "dashboard"}
	m := New(cfg, nil, nil, nil, libs, nil)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = updated.(Model)

	if m.screen != screenDashboard {
		t.Fatalf("expected screenDashboard with Home=dashboard, got %v", m.screen)
	}

	out := m.View().Content
	for _, want := range []string{
		"Dashboard",
		"Now playing",
		"Listening",
		"Jump back in",
		"Recently added",
		"Unplayed picks",
		"Playlists",
		"loading…",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in dashboard view", want)
		}
	}
	t.Log("\n" + out)
}

// TestFormatArtistInfoReflowsBio asserts the bio is split into
// paragraphs at \r\n (Plex's paragraph marker) with internal
// whitespace within each paragraph collapsed, then visually
// separated by a blank line.
func TestFormatArtistInfoReflowsBio(t *testing.T) {
	a := &media.ArtistMetadata{
		Title: "Al Green",
		// Two paragraphs separated by \r\n, each with cosmetic
		// internal whitespace we expect to be collapsed.
		Summary: "A preeminent R&B singer.\r\n  Green was born in   Forrest City.",
		Genres:  []string{"R&B"},
	}
	out := formatArtistInfo(a)
	// First chunk of the body (before the bio/tags separator).
	bio := strings.SplitN(out, "\n\n"+"Genres", 2)[0]
	wantParagraphs := []string{
		"A preeminent R&B singer.",
		"Green was born in Forrest City.",
	}
	for _, p := range wantParagraphs {
		if !strings.Contains(bio, p) {
			t.Errorf("expected paragraph %q in bio, got:\n%s", p, bio)
		}
	}
	// Paragraphs should be separated by a blank line.
	if !strings.Contains(bio, "singer.\n\nGreen") {
		t.Errorf("expected blank-line separator between paragraphs, got:\n%q", bio)
	}
}

// TestInfoModalRendersArtistMetadata covers the artist info modal:
// pressing 'i' on the albums level should open it with the bio +
// tag lists drawn from the fetched ArtistMetadata.
func TestInfoModalRendersArtistMetadata(t *testing.T) {
	m := newQueueModel(t)
	m.showQueue = false
	m.level = levelAlbums
	m.artistMeta = &media.ArtistMetadata{
		Title:     "Earth Tongue",
		Summary:   "Psych-rock duo from Wellington, NZ.",
		Genres:    []string{"psych rock", "fuzz"},
		Countries: []string{"New Zealand"},
		Similar:   []string{"Pond", "King Gizzard"},
	}
	upd, _ := m.Update(tea.KeyPressMsg{Code: 'i', Text: "i"})
	m = upd.(Model)
	if !m.showInfo {
		t.Fatal("expected info modal to open on 'i'")
	}
	out := m.View().Content
	for _, want := range []string{"Earth Tongue", "Psych-rock duo", "psych rock, fuzz", "Pond, King Gizzard"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in info modal", want)
		}
	}
}

// TestHomeScreenDefaultsToLibrary documents the default startup
// screen — library, not dashboard. Set Home = "dashboard" to opt
// in to the dashboard landing page.
func TestHomeScreenDefaultsToLibrary(t *testing.T) {
	libs := []media.MusicLibrary{{Key: "1", Title: "Music"}}
	cfg := config.Config{ServerURL: "https://x", PlexToken: "t"}
	m := New(cfg, nil, nil, nil, libs, nil)
	if m.screen != screenBrowser {
		t.Errorf("default screen should be library, got %v", m.screen)
	}
}

// TestTabSwitchesDashboardAndBrowser drives the Tab key to confirm the
// two screens flip cleanly without losing any state.
func TestTabSwitchesDashboardAndBrowser(t *testing.T) {
	libs := []media.MusicLibrary{{Key: "1", Title: "Music"}}
	m := New(config.Config{ServerURL: "https://x", PlexToken: "t"}, nil, nil, nil, libs, nil)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = updated.(Model)
	if m.screen != screenBrowser {
		t.Fatalf("default screen should be library, got %v", m.screen)
	}
	upd, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	m = upd.(Model)
	if m.screen != screenDashboard {
		t.Errorf("tab from library should go to dashboard, got %v", m.screen)
	}
	upd, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	m = upd.(Model)
	if m.screen != screenBrowser {
		t.Errorf("tab from dashboard should go to library, got %v", m.screen)
	}
}

// TestSearchModalAcceptsLetterKeys guards against the regression where the
// shared KeyMap bound vim letters (h/j/k/l) as aliases for navigation, so
// typing them into the search field got swallowed instead of inserted.
func TestSearchModalAcceptsLetterKeys(t *testing.T) {
	m := newQueueModel(t)
	m.showQueue = false
	m.library = &library.Library{}
	m.librarySyncing = false
	var openCmd tea.Cmd
	m.search, openCmd = m.search.Open()
	_ = openCmd

	// Type "look" — every one of these letters previously matched a
	// navigation binding (l = Enter alias, k = Up alias, etc.).
	for _, r := range "look" {
		upd, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = upd.(Model)
	}
	if got := m.search.input.Value(); got != "look" {
		t.Errorf("expected search query 'look', got %q", got)
	}
	if !m.search.IsOpen() {
		t.Error("search modal should still be open — l must not trigger Enter")
	}
}

// TestSettingsEditAcceptsLetterKeys guards the same regression in the
// settings edit flow: typing 'l' or 'h' into an Input must not commit
// (they're aliases for Enter/Back via the navigation KeyMap).
func TestSettingsEditAcceptsLetterKeys(t *testing.T) {
	libs := []media.MusicLibrary{{Key: "1", Title: "Music"}}
	cfg := config.Config{ServerURL: "", PlexToken: "abcd"}
	m := New(cfg, nil, nil, nil, libs, nil)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(Model)
	for _, f := range m.settings.fields {
		if c := f.field.Init(); c != nil {
			if msg := c(); msg != nil {
				upd, _ := m.Update(msg)
				m = upd.(Model)
			}
		}
	}

	// Cursor on Server URL, press enter to start editing.
	m.screen = screenSettings
	m.settings.cursor = settingsFieldIndex(t, m, "Server URL")
	upd, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = upd.(Model)
	if !m.settings.editing {
		t.Fatal("expected to be in edit mode after enter")
	}

	// Type "http". 'h' previously matched Back (aliased to h).
	for _, r := range "http" {
		upd, _ = m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = upd.(Model)
	}
	if !m.settings.editing {
		t.Error("settings should still be in edit mode — h must not trigger Back")
	}
	if got := m.settings.values.ServerURL; got != "http" {
		t.Errorf("expected ServerURL value 'http', got %q", got)
	}
}

// TestSettingsValidationBlocksCommit ensures that an invalid ServerURL
// keeps the user in edit mode (so they can fix it) instead of silently
// committing garbage to config.toml.
func TestSettingsValidationBlocksCommit(t *testing.T) {
	libs := []media.MusicLibrary{{Key: "1", Title: "Music"}}
	cfg := config.Config{ServerURL: "", PlexToken: "abcd"}
	m := New(cfg, nil, nil, nil, libs, nil)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(Model)
	for _, f := range m.settings.fields {
		if c := f.field.Init(); c != nil {
			if msg := c(); msg != nil {
				upd, _ := m.Update(msg)
				m = upd.(Model)
			}
		}
	}

	m.screen = screenSettings
	m.settings.cursor = settingsFieldIndex(t, m, "Server URL")
	upd, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = upd.(Model)

	// Type "not-a-url" (no scheme — should fail validateServerURL).
	for _, r := range "ftp://x" {
		// Use Text only so non-letter runes don't accidentally match Code.
		upd, _ = m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = upd.(Model)
	}
	// Press enter — validation should block the commit.
	upd, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = upd.(Model)

	if !m.settings.editing {
		t.Error("invalid input must keep edit mode open, not commit")
	}
	if m.cfg.ServerURL == "ftp://x" {
		t.Error("invalid URL must NOT be persisted to cfg")
	}
}

// TestDeleteQueueItemBeforePlaying covers deleting a non-playing track that
// sits before the playing one — queueIdx must decrement.
func TestDeleteQueueItemBeforePlaying(t *testing.T) {
	m := newQueueModel(t)
	m.queueList.Select(0) // cursor on "I'm a Ram" (not playing)
	m.deleteQueueItem()

	if len(m.queue) != 2 {
		t.Fatalf("expected 2 tracks left, got %d", len(m.queue))
	}
	if got := m.queue[0].Title; got != "Tired of Being Alone" {
		t.Errorf("expected playing track to shift to idx 0, got %q", got)
	}
	if m.queueIdx != 0 {
		t.Errorf("queueIdx should now be 0, got %d", m.queueIdx)
	}
}
