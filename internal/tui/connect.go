package tui

import (
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/tipii/amptui/internal/backend"
	"github.com/tipii/amptui/internal/config"
	"github.com/tipii/amptui/internal/imgcache"
)

// Connecting to a server while the app runs: the first one, or another
// one or another account later on. connect starts over with a fresh
// Model, and serverReply keeps the previous server's late answers out of
// it.

// connection is the part of a config that says which server, as whom:
// what has to differ for it to mean another connection.
type connection struct {
	jellyfin                       bool // an unset backend means Plex too
	url, token, username, password string
}

func connectionOf(c config.Config) connection {
	if c.IsJellyfin() {
		return connection{jellyfin: true, url: c.ServerURL, username: c.JellyfinUsername, password: c.JellyfinPassword}
	}
	return connection{url: c.ServerURL, token: c.PlexToken}
}

// serverID identifies the server m.client talks to: what a saved session
// and the cached artwork belong to. Not taken from m.cfg, which can
// already name the next server (see connectionPending).
func (m Model) serverID() string { return m.connected.Backend + "|" + m.connected.ServerURL }

// connectionPending reports whether the config names another connection
// than the one in use: typed in settings, but not switched to yet.
func (m Model) connectionPending() bool {
	return m.client != nil && connectionOf(m.cfg) != connectionOf(m.connected)
}

// connectionNotice is what the settings screen says about a pending
// connection.
func (m Model) connectionNotice() string {
	switch {
	case !m.connectionPending():
		return ""
	case !m.cfg.IsValid():
		return "these server details are incomplete: still connected to the previous server"
	case len(m.queue) > 0:
		return "leaving settings connects to the new server, and clears the queue"
	}
	return "leaving settings connects to the new server"
}

// connect moves to the server m.cfg describes. What's playing ends, and
// everything that came from the previous server goes.
//
// It returns a new Model carrying over what isn't about the server,
// instead of clearing this one: IDs collide between servers (Plex's are
// small numbers), so a field missed when clearing would quietly show or
// play the wrong thing, while one missed here is merely reset.
func (m Model) connect() (Model, tea.Cmd) {
	var cmds []tea.Cmd
	if m.client != nil {
		// Tell the old server the play is over, while it's still ours.
		m.nowPlaying = nil
		cmds = append(cmds, m.reportPlayback(time.Now()))
		if m.player != nil {
			_ = m.player.Stop()
		}
		// Image IDs are derived from item IDs, so the terminal would show
		// its copies of the old covers for the new server's items.
		cmds = append(cmds, tea.Raw("\x1b_Ga=d,d=A,q=2\x1b\\"))
	}

	next := New(m.cfg, backend.New(m.cfg), m.player, m.playerErr, nil, nil)
	next.conn = m.conn + 1
	imgcache.SetNamespace(next.serverID())

	next.auth, next.mpris, next.diskStats = m.auth, m.mpris, m.diskStats
	next.screen, next.settingsReturn, next.settings = m.screen, m.settingsReturn, m.settings
	next.settings.notice = ""
	next.shuffle, next.repeat = m.shuffle, m.repeat
	next.playerErrSeq = m.playerErrSeq
	next.spinner, next.spinning = m.spinner, m.spinning
	next.picMode, next.kittyApplied, next.useChafa = m.picMode, m.kittyApplied, m.useChafa
	// Downloads under way finish from the server they came from: each job
	// holds its own client.
	next.downloadJobs, next.nextDownloadJobID = m.downloadJobs, m.nextDownloadJobID
	next.downloadStatus, next.downloadStatusAt, next.downloadErr = m.downloadStatus, m.downloadStatusAt, m.downloadErr
	next.dl, next.downloadPolling = m.dl, m.downloadPolling

	if m.width > 0 {
		sized, cmd := next.update(tea.WindowSizeMsg{Width: m.width, Height: m.height})
		next = sized.(Model)
		cmds = append(cmds, cmd)
	}
	cmds = append(cmds, next.publishMedia(), fetchLibraries(next.client), fetchServerName(next.client))
	return next, tea.Batch(cmds...)
}

// serverReply is an answer from the server that was in use when it was
// asked for: conn is Model.conn at that time.
type serverReply struct {
	conn int
	msg  tea.Msg
}

// tagReplies marks the server's answers among cmd's messages with conn,
// so Update can drop those still coming in from a previous server. It
// wraps every command in one place, rather than each fetch having to
// remember to.
func tagReplies(conn int, cmd tea.Cmd) tea.Cmd {
	if cmd == nil {
		return nil
	}
	return func() tea.Msg {
		switch msg := cmd().(type) {
		case tea.BatchMsg:
			for i := range msg {
				msg[i] = tagReplies(conn, msg[i])
			}
			return msg
		case librariesReadyMsg, libraryReadyMsg, libraryErrMsg, serverNameMsg,
			dashAlbumsMsg, dashHistoryMsg, dashPlaylistsMsg, playlistTracksMsg,
			artistMetaMsg, albumMetaMsg, thumbReadyMsg, chafaReadyMsg, mediaArtMsg:
			return serverReply{conn, msg}
		default:
			return msg
		}
	}
}
