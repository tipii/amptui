// Package plextest stands in for Plex in tests: a server with a few
// tracks on it, and plex.tv's side of signing in (Account). It answers
// only what amptui asks for.
package plextest

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strings"
	"sync"
)

// Token is what a Server accepts.
const Token = "test-token"

// ID is a Server's machine identifier, unless it says otherwise.
const ID = "plextest-server"

// Track is one track on a Server.
type Track struct {
	Key, Title, AlbumKey, Album, ArtistKey, Artist string
}

// Server is an http.Handler. Lock it to change or read anything.
type Server struct {
	sync.Mutex
	Name     string
	ID       string // machine identifier, if not the usual one
	Tracks   []Track
	NoMusic  bool           // only a film library
	Cover    color.Color    // what every cover is filled with
	Requests map[string]int // by path
	Timeline []string       // "ratingKey state", as reported
	Probes   []string       // tokens sent along when asking for /identity
	// HoldArt, if set, keeps artwork requests waiting until it's closed.
	HoldArt chan struct{}
}

type object = map[string]any

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.Lock()
	hold := s.HoldArt
	s.Unlock()
	if hold != nil && strings.HasPrefix(r.URL.Path, "/photo/") {
		<-hold
	}

	s.Lock()
	defer s.Unlock()
	if s.Requests == nil {
		s.Requests = map[string]int{}
	}
	path, q := r.URL.Path, r.URL.Query()
	s.Requests[path]++
	send := func(container object) { _ = json.NewEncoder(w).Encode(object{"MediaContainer": container}) }

	if path == "/identity" { // open to anyone, as on a real server
		s.Probes = append(s.Probes, r.Header.Get("X-Plex-Token"))
		send(object{"machineIdentifier": cmp.Or(s.ID, ID)})
		return
	}
	if cmp.Or(r.Header.Get("X-Plex-Token"), q.Get("X-Plex-Token")) != Token {
		http.Error(w, "<html>unauthorized</html>", http.StatusUnauthorized)
		return
	}
	switch {
	case path == "/":
		send(object{"friendlyName": s.Name})
	case path == "/library/sections/all":
		dirs := []object{{"key": "1", "type": "movie", "title": "Films", "uuid": s.Name + "-films"}}
		if !s.NoMusic {
			dirs = append(dirs, object{"key": "2", "type": "artist", "title": "Music", "uuid": s.Name + "-music", "contentChangedAt": 1})
		}
		send(object{"Directory": dirs})
	case path == "/library/sections/2/all" && q.Get("type") == "10":
		var md []object
		for i, t := range s.Tracks {
			md = append(md, object{"type": "track", "ratingKey": t.Key, "title": t.Title, "index": i + 1, "duration": 30000,
				"parentRatingKey": t.AlbumKey, "parentTitle": t.Album, "grandparentRatingKey": t.ArtistKey, "grandparentTitle": t.Artist,
				"Media": []object{{"Part": []object{{"key": "/library/parts/" + t.Key + "/file.wav"}}}}})
		}
		send(object{"totalSize": len(md), "Metadata": md})
	case strings.HasPrefix(path, "/library/parts/"):
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(silence(30))
	case strings.HasPrefix(path, "/photo/"):
		img := image.NewRGBA(image.Rect(0, 0, 8, 8))
		for i := range 64 {
			img.Set(i%8, i/8, s.Cover)
		}
		_ = png.Encode(w, img)
	case path == "/:/timeline":
		s.Timeline = append(s.Timeline, fmt.Sprintf("%s %s", q.Get("ratingKey"), q.Get("state")))
	default:
		send(object{}) // nothing of that kind here
	}
}

// silence is a WAV file of n seconds of it.
func silence(n int) []byte {
	const rate = 8000
	var b bytes.Buffer
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+n*rate))
	b.WriteString("WAVEfmt ")
	_ = binary.Write(&b, binary.LittleEndian, struct {
		Size             uint32
		Format, Channels uint16
		Rate, ByteRate   uint32
		Align, Bits      uint16
	}{16, 1, 1, rate, rate, 1, 8})
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(n*rate))
	b.Write(bytes.Repeat([]byte{128}, n*rate))
	return b.Bytes()
}
