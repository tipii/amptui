package plex

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tipii/amptui/internal/plextest"
)

func account(t *testing.T, acc *plextest.Account) *Auth {
	t.Helper()
	h := httptest.NewServer(acc)
	t.Cleanup(h.Close)
	a := NewAuth(h.URL)
	a.Poll = time.Millisecond
	return a
}

func TestWait(t *testing.T) {
	ctx := context.Background()
	acc := &plextest.Account{Failures: maxFailures - 1}
	a := account(t, acc)
	pin, err := a.NewPin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if u := pin.URL(); !strings.HasPrefix(u, "https://app.plex.tv/auth#?") || !strings.Contains(u, "code=pin-code") ||
		!strings.Contains(u, "clientID="+clientIdentifier) {
		t.Errorf("sign-in page: %s", u)
	}
	go func() {
		for signed := false; !signed; time.Sleep(time.Millisecond) {
			acc.Lock()
			signed = acc.Polls > maxFailures+3 // past the failures, and not signed in yet
			acc.SignedIn = signed
			acc.Unlock()
		}
	}()
	if token, err := a.Wait(ctx, pin); err != nil || token != plextest.AccountToken {
		t.Errorf("Wait = %q, %v", token, err)
	}

	if _, err := account(t, &plextest.Account{Expired: true}).Wait(ctx, pin); !errors.Is(err, ErrPinExpired) {
		t.Errorf("a pin plex.tv has dropped: %v", err)
	}
	old := pin
	old.expires = time.Now().Add(-time.Second)
	if _, err := a.Wait(ctx, old); !errors.Is(err, ErrPinExpired) {
		t.Errorf("a pin past its time: %v", err)
	}
	if _, err := account(t, &plextest.Account{Failures: 1000}).Wait(ctx, pin); err == nil || errors.Is(err, ErrPinExpired) {
		t.Errorf("plex.tv being down: %v", err)
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := a.Wait(stopped, pin); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

func TestServers(t *testing.T) {
	a := account(t, &plextest.Account{Resources: []plextest.Resource{
		{Name: "TV", Provides: "client,player", AccessToken: "x", Owned: true, Presence: true},
		{Name: "asleep", Provides: "server", AccessToken: "x", Owned: true},
		{Name: "theirs", Provides: "server", AccessToken: "x", SourceTitle: "Sam", Presence: true},
		{Name: "no token", Provides: "server", SourceTitle: "Sam", Presence: true},
		{Name: "mine", Provides: "client,server", AccessToken: "x", Owned: true, Presence: true},
	}})
	got, err := a.Servers(context.Background(), plextest.AccountToken)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range got {
		names = append(names, s.Name)
	}
	if want := []string{"mine", "theirs", "asleep"}; !slices.Equal(names, want) {
		t.Errorf("servers = %v, want %v", names, want)
	}
	if got[0].Owner != "" || got[1].Owner != "Sam" {
		t.Errorf("owners = %q, %q", got[0].Owner, got[1].Owner)
	}
	if _, err := a.Servers(context.Background(), "stale"); err == nil {
		t.Error("a refused token went unnoticed")
	}
}

func TestRoutes(t *testing.T) {
	s := Server{plainLAN: true, conns: []connection{
		{URI: "https://relay:8443", Relay: true},
		{URI: "https://remote:32400", Address: "203.0.113.5", Port: 32400},
		{URI: "http://remote:32400", Address: "203.0.113.5", Port: 32400},
		{URI: "https://local:32400", Address: "192.168.1.10", Port: 32400, Local: true},
	}}
	check := func(want ...string) {
		t.Helper()
		var got []string
		for _, r := range s.routes() {
			got = append(got, r.URL)
			if r.Relay != strings.Contains(r.URL, "relay") {
				t.Errorf("%s: relay = %v", r.URL, r.Relay)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("routes = %v, want %v", got, want)
		}
	}
	check("https://local:32400", "http://192.168.1.10:32400", "https://remote:32400", "https://relay:8443")
	s.plainLAN = false // away from home
	check("https://local:32400", "https://remote:32400", "https://relay:8443")
}

func lan(t *testing.T, raw string) connection {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	return connection{Address: u.Hostname(), Port: port, URI: raw, Local: true}
}

func TestReach(t *testing.T) {
	ctx := context.Background()
	stranger, right := &plextest.Server{ID: "another"}, &plextest.Server{Name: "Demo"}
	sh, rh := httptest.NewServer(stranger), httptest.NewTLSServer(right)
	defer sh.Close()
	defer rh.Close()
	old := http.DefaultTransport
	http.DefaultTransport = rh.Client().Transport
	defer func() { http.DefaultTransport = old }()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "https://" + l.Addr().String()
	l.Close()

	// The local addresses are dead and someone else's; the remote one works.
	remote := connection{URI: rh.URL}
	s := Server{Name: "Demo", Token: plextest.Token, id: plextest.ID, plainLAN: true,
		conns: []connection{{URI: "https://127.0.0.1:1", Relay: true}, remote, lan(t, dead), lan(t, sh.URL)}}
	route, err := s.Reach(ctx)
	if err != nil || route != (Route{URL: rh.URL}) {
		t.Errorf("Reach = %+v, %v", route, err)
	}
	if n := stranger.Requests["/identity"]; n != 1 || len(stranger.Requests) != 1 {
		t.Errorf("the other machine was asked for %v", stranger.Requests)
	}
	for _, tok := range slices.Concat(stranger.Probes, right.Probes) {
		if tok != "" {
			t.Error("the token was sent before knowing who was there")
		}
	}

	s.Token = "revoked"
	if _, err := s.Reach(ctx); !errors.Is(err, ErrRefused) {
		t.Errorf("a refused token: %v", err)
	}
	s.conns = s.conns[2:]
	if _, err := s.Reach(ctx); err == nil || !strings.Contains(err.Error(), "didn't answer") {
		t.Errorf("nothing answering: %v", err)
	}
}
