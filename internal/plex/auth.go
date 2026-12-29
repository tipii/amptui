package plex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tipii/amptui/internal/media"
)

// Signing in goes through plex.tv, in the user's browser: NewPin, open
// Pin.URL, Wait for the account's token, list its Servers, and find a way
// to Reach one. amptui never sees the password, and keeps only the token
// for the server that was picked.
//
// These are Plex's long-lived tokens. It also has newer ones that last a
// week and are renewed with a signing key; moving to them would mostly
// change this file.

const (
	plexTV       = "https://plex.tv"
	signInPage   = "https://app.plex.tv/auth#?"
	probeTimeout = 5 * time.Second
	// maxFailures is how many polls in a row may fail before Wait gives up.
	maxFailures = 10
)

// ErrPinExpired means nobody signed in in time.
var ErrPinExpired = errors.New("the sign-in link expired before it was used")

// errNotFound is plex.tv not knowing what it was asked for: a pin it has
// dropped.
var errNotFound = errors.New("plex.tv doesn't know it")

// Auth talks to plex.tv.
type Auth struct {
	http *http.Client
	base string
	// Poll is how often Wait asks whether the user has signed in.
	Poll time.Duration
}

// NewAuth uses plex.tv, or base if it isn't empty.
func NewAuth(base string) *Auth {
	return &Auth{http: &http.Client{Timeout: 15 * time.Second}, base: cmp.Or(base, plexTV), Poll: time.Second}
}

func (a *Auth) call(ctx context.Context, method, path, token string, v any) error {
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, nil)
	if err != nil {
		return media.RedactErr(err)
	}
	identify(req)
	if token != "" {
		req.Header.Set("X-Plex-Token", token)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return media.RedactErr(err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated:
	case http.StatusNotFound:
		return errNotFound
	default:
		return fmt.Errorf("plex.tv answered %s", resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		return fmt.Errorf("reading plex.tv's answer: %w", err)
	}
	return nil
}

// Pin is one sign-in under way.
type Pin struct {
	id      int64
	code    string
	expires time.Time
}

// NewPin starts a sign-in.
func (a *Auth) NewPin(ctx context.Context) (Pin, error) {
	var body struct {
		ID        int64  `json:"id"`
		Code      string `json:"code"`
		ExpiresIn int    `json:"expiresIn"`
	}
	if err := a.call(ctx, http.MethodPost, "/api/v2/pins?strong=true", "", &body); err != nil {
		return Pin{}, err
	}
	if body.ID == 0 || body.Code == "" {
		return Pin{}, errors.New("plex.tv didn't give a sign-in code")
	}
	return Pin{body.ID, body.Code, time.Now().Add(time.Duration(body.ExpiresIn) * time.Second)}, nil
}

// URL is the page where the user signs in.
func (p Pin) URL() string {
	return signInPage + url.Values{
		"clientID":                 {clientIdentifier},
		"code":                     {p.code},
		"context[device][product]": {product},
	}.Encode()
}

// Wait returns the account's token once the user has signed in. A few
// failed polls are ridden out; ErrPinExpired means it's too late.
func (a *Auth) Wait(ctx context.Context, p Pin) (string, error) {
	path := "/api/v2/pins/" + strconv.FormatInt(p.id, 10) + "?" + url.Values{"code": {p.code}}.Encode()
	for failures := 0; ; {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(a.Poll):
		}
		if time.Now().After(p.expires) {
			return "", ErrPinExpired
		}
		var body struct {
			AuthToken string `json:"authToken"` // null until then
		}
		err := a.call(ctx, http.MethodGet, path, "", &body)
		switch {
		case errors.Is(err, errNotFound):
			return "", ErrPinExpired
		case err != nil:
			if failures++; failures >= maxFailures {
				return "", err
			}
		case body.AuthToken != "":
			return body.AuthToken, nil
		default:
			failures = 0
		}
	}
}

// Server is a Plex Media Server an account can use. Its address isn't
// known until Reach has found one.
type Server struct {
	Name string
	// Owner is who shares it, empty if it's the account's own.
	Owner string
	// Online is whether plex.tv is in touch with it.
	Online bool
	// Token is for this server.
	Token string

	id string
	// plainLAN allows unencrypted requests to its local addresses: we're
	// on the same network, and it doesn't insist on encryption.
	plainLAN bool
	conns    []connection
}

type connection struct {
	Address string `json:"address"`
	Port    int    `json:"port"`
	URI     string `json:"uri"`
	Local   bool   `json:"local"`
	Relay   bool   `json:"relay"`
}

// Servers lists what the account can use: online first, then its own.
func (a *Auth) Servers(ctx context.Context, token string) ([]Server, error) {
	var body []struct {
		Name                 string       `json:"name"`
		Provides             string       `json:"provides"`
		ClientIdentifier     string       `json:"clientIdentifier"`
		AccessToken          string       `json:"accessToken"`
		SourceTitle          string       `json:"sourceTitle"`
		Owned                bool         `json:"owned"`
		Presence             bool         `json:"presence"`
		HTTPSRequired        bool         `json:"httpsRequired"`
		PublicAddressMatches bool         `json:"publicAddressMatches"`
		Connections          []connection `json:"connections"`
	}
	if err := a.call(ctx, http.MethodGet, "/api/v2/resources?includeHttps=1&includeRelay=1&includeIPv6=1", token, &body); err != nil {
		return nil, err
	}
	var out []Server
	for _, r := range body {
		// Players are listed too. A server without its own token is left
		// out: the account's isn't for handing to someone else's server.
		if !slices.Contains(strings.Split(r.Provides, ","), "server") || r.AccessToken == "" {
			continue
		}
		s := Server{Name: r.Name, Online: r.Presence, Token: r.AccessToken, id: r.ClientIdentifier,
			plainLAN: r.PublicAddressMatches && !r.HTTPSRequired, conns: r.Connections}
		if !r.Owned {
			s.Owner = cmp.Or(r.SourceTitle, "someone else")
		}
		out = append(out, s)
	}
	rank := func(s Server) int {
		n := 0
		if !s.Online {
			n += 2
		}
		if s.Owner != "" {
			n++
		}
		return n
	}
	slices.SortStableFunc(out, func(a, b Server) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)))
	})
	return out, nil
}

// Route is a working address of a server.
type Route struct {
	URL string
	// Relay means it goes through Plex's servers, which limit the bitrate.
	Relay bool
}

// routes are the addresses worth trying, best first: local, local without
// encryption where that's fine, remote, relayed. The token would cross the
// internet in the clear on a remote http address, so those are left out.
func (s Server) routes() []Route {
	var out []Route
	add := func(u string, relay bool) {
		if u != "" && !slices.ContainsFunc(out, func(r Route) bool { return r.URL == u }) {
			out = append(out, Route{u, relay})
		}
	}
	secure := func(c connection) bool { return strings.HasPrefix(c.URI, "https://") }
	for _, c := range s.conns {
		if c.Local && !c.Relay && secure(c) {
			add(c.URI, false)
		}
	}
	if s.plainLAN {
		for _, c := range s.conns {
			if c.Local && !c.Relay && c.Address != "" {
				add("http://"+net.JoinHostPort(c.Address, strconv.Itoa(c.Port)), false)
			}
		}
	}
	for _, c := range s.conns {
		if !c.Local && !c.Relay && secure(c) {
			add(c.URI, false)
		}
	}
	for _, c := range s.conns {
		if c.Relay && secure(c) {
			add(c.URI, true)
		}
	}
	return out
}

// Reach finds the best address that answers, and checks that the server
// takes our token there.
func (s Server) Reach(ctx context.Context) (Route, error) {
	routes := s.routes()
	probing, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	answers := make([]chan bool, len(routes))
	for i, r := range routes {
		answers[i] = make(chan bool, 1)
		go func() { answers[i] <- s.isAt(probing, r.URL) }()
	}
	err := errors.New("it didn't answer at any address Plex has for it")
	for i, r := range routes {
		if !<-answers[i] {
			continue
		}
		if _, err = New(r.URL, s.Token).ServerName(ctx); err == nil {
			return r, nil
		}
	}
	return Route{}, err
}

// probeHTTP doesn't follow redirects: the address itself has to work.
var probeHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// isAt reports whether this very server answers at addr. A local address
// can be some other machine on the network we're on, and that one mustn't
// get the token, so it's asked who it is without it.
func (s Server) isAt(ctx context.Context, addr string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr+"/identity", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Accept", "application/json")
	resp, err := probeHTTP.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var body struct {
		MediaContainer struct {
			MachineIdentifier string `json:"machineIdentifier"`
		}
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body)
	return err == nil && resp.StatusCode == http.StatusOK && s.id != "" && body.MediaContainer.MachineIdentifier == s.id
}
