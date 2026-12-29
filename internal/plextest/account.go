package plextest

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
)

// AccountToken is what signing in gives. It isn't good for any server.
const AccountToken = "account-token"

// Account stands in for plex.tv's side of signing in, as an http.Handler.
// Lock it to change anything.
type Account struct {
	sync.Mutex
	SignedIn  bool // the user has finished in the browser
	Expired   bool
	Failures  int // answer 500 to this many polls
	Polls     int
	Resources []Resource
}

// Resource is a device on the account, as plex.tv lists it.
type Resource struct {
	Name                 string       `json:"name"`
	Provides             string       `json:"provides"`
	ClientIdentifier     string       `json:"clientIdentifier"`
	AccessToken          string       `json:"accessToken,omitempty"`
	SourceTitle          string       `json:"sourceTitle,omitempty"`
	Owned                bool         `json:"owned"`
	Presence             bool         `json:"presence"`
	HTTPSRequired        bool         `json:"httpsRequired"`
	PublicAddressMatches bool         `json:"publicAddressMatches"`
	Connections          []Connection `json:"connections"`
}

type Connection struct {
	Address string `json:"address"`
	Port    int    `json:"port"`
	URI     string `json:"uri"`
	Local   bool   `json:"local"`
	Relay   bool   `json:"relay"`
}

func (a *Account) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.Lock()
	defer a.Unlock()
	send := func(status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.Header.Get("X-Plex-Client-Identifier") == "" {
		send(http.StatusBadRequest, object{})
		return
	}
	pin := object{"id": 7, "code": "pin-code", "expiresIn": 1800, "authToken": nil}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v2/pins" && r.FormValue("strong") == "true":
		send(http.StatusCreated, pin)
	case strings.HasPrefix(r.URL.Path, "/api/v2/pins/"):
		a.Polls++
		switch {
		case a.Failures > 0:
			a.Failures--
			send(http.StatusInternalServerError, object{})
		case a.Expired || r.URL.Path != "/api/v2/pins/7" || r.FormValue("code") != "pin-code":
			send(http.StatusNotFound, object{})
		default:
			if a.SignedIn {
				pin["authToken"] = AccountToken
			}
			send(http.StatusOK, pin)
		}
	case r.URL.Path == "/api/v2/resources":
		if r.Header.Get("X-Plex-Token") != AccountToken {
			send(http.StatusUnauthorized, object{})
			return
		}
		send(http.StatusOK, a.Resources)
	default:
		send(http.StatusNotFound, object{})
	}
}
