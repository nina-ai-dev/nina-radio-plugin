// Package plugin is the internet radio: a fixed list of stations, one played at a time on a Music Player Daemon,
// what is playing told with a revision, and a station that gives no sound told apart from a player that is not there.
// The same module at home and in the car (s-5a657c06): Nina's tasks call its tools, and her screens or the car's
// view call its /ui routes.
//
// On Nina's plugin contract (nina-live wasmplug/ABI.md), driven by her calls and no goroutines of its own:
//
//   - Tool: radio_stations, radio_now (reads), radio_play {station}, radio_next, radio_stop;
//   - UI: GET /ui/state, GET /ui/stations, POST /ui/play {"station"}, POST /ui/next, POST /ui/stop;
//   - Tick: a station starting is watched until it is heard (Settle); one playing is checked every Watch, and two
//     readings in a row without sound are a station gone quiet.
//
// Every answer and event carries its state's revision and its start's id: a view that comes back reads /ui/state.
//
// The behaviour is nina-core music/'s (Apache-2.0, NOTICE), the person's rules of 2026-12-04..06 kept: a station is
// heard only when the player decodes it; the person's own pick that gives no sound is warned and set aside, not
// swapped for another; "next" gives way silently past a station that will not play and never brings back the one
// left; a player that is not there sets no station aside, and the warning names the player; the words told never
// carry an address or a decoder's message. Not here: her taste, the time of day, Home Assistant, the player's volume
// and her voice's pause (the car's audio service ducks and pauses; at home, Nina's own).
package plugin

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// Socket event kinds (ABI.md sock_recv).
const (
	KindOpen   = 1
	KindFrame  = 2
	KindClosed = 3
)

const (
	// Settle: how long a starting station may take to give sound (nina-core's 8 s).
	Settle = 8 * time.Second
	// Watch: how often a playing station is checked.
	Watch = 4 * time.Second
)

// Host is what it needs of Nina: the service's socket, her events, her log and clock.
type Host interface {
	SockOpen(spec string) (uint32, error)
	SockSend(id uint32, line string) error
	SockRecv(id uint32, waitMs uint32) (kind int, data string, err error)
	SockClose(id uint32)
	Tell(action string, arg []byte) error
	JSON(doc []byte, path string, out []byte) (int, error) // Nina's json facility: a value at a path
	Log(line string)
	Now() time.Time
}

// State is what the radio says of itself (every answer and event).
type State struct {
	Revision int    // counts each change within a start
	Start    string // this start's id
	State    string // stopped, starting, playing
	Station  string // its id
	Name     string
	Asked    string // what the person last asked: playing or stopped
	Warning  string // the last thing that went wrong, in plain words
}

// JSON is the state as it is answered and told.
func (s State) JSON() []byte {
	return newObj().num("revision", s.Revision).str("start", s.Start).str("state", s.State).
		opt("station", s.Station).opt("name", s.Name).str("asked", s.Asked).opt("warning", s.Warning).done()
}

// Plugin is the radio.
type Plugin struct {
	H Host

	stations []Station
	aside    map[string]bool // stations that gave no sound: not chosen by "next" again
	m        mpd
	st       State
	pick     bool      // the station starting was the person's own pick (warned, not swapped)
	left     string    // the station "next" left: never brought back by it
	tried    int       // stations tried by this "next"
	since    time.Time // the station's start, or the last watch
	quiet    int       // readings in a row without sound
	elapsed  float64
	probed   bool
	clock    time.Time // the last tick's time: its only clock, Nina's (her clock in a test, the car's in the car)
}

// Start loads its stations.
func (p *Plugin) Start() error {
	if p.stations == nil {
		p.stations = Stations
	}
	p.aside = map[string]bool{}
	p.m = mpd{h: p.H}
	p.st = State{Start: strconv.FormatInt(p.H.Now().UnixMilli(), 36), State: "stopped", Asked: "stopped"}
	return nil
}

// changed counts a new revision and tells her screens.
func (p *Plugin) changed() {
	p.st.Revision++
	p.H.Tell("plugin_event", newObj().str("kind", "radio_state").raw("data", p.st.JSON()).done())
}

func (p *Plugin) find(words string) (Station, bool) {
	if s, ok := byID(p.stations, words); ok {
		return s, true
	}
	return byName(p.stations, words)
}

// Play is the person's own pick: warned, not swapped, when it gives no sound.
func (p *Plugin) Play(words string) error {
	s, ok := p.find(words)
	if !ok {
		return errors.New("no station called " + strings.TrimSpace(words) + " on the radio's list")
	}
	p.st.Asked, p.st.Warning, p.pick, p.tried = "playing", "", true, 0
	return p.begin(s)
}

// Next is the list's next station after the one playing (or the last), past stations set aside; one that will not
// play gives way silently to the one after it, never back to the one left.
func (p *Plugin) Next() error {
	if p.st.Station == "" {
		return errors.New("nothing is playing")
	}
	p.left, p.pick, p.tried = p.st.Station, false, 0
	p.st.Asked, p.st.Warning = "playing", ""
	return p.onward(p.st.Station)
}

func (p *Plugin) onward(after string) error {
	s, ok := p.after(after)
	if !ok {
		p.st.State, p.st.Station, p.st.Name, p.st.Asked = "stopped", "", "", "stopped"
		p.st.Warning = "No other station on the list would play."
		p.m.stop()
		p.changed()
		return errors.New("no other station would play")
	}
	return p.begin(s)
}

// after is the station following id in the list, past those set aside and the one left.
func (p *Plugin) after(id string) (Station, bool) {
	at := 0
	for i, s := range p.stations {
		if s.ID == id {
			at = i + 1
		}
	}
	for k := 0; k < len(p.stations); k++ {
		s := p.stations[(at+k)%len(p.stations)]
		if !p.aside[s.ID] && s.ID != p.left && s.ID != id {
			return s, true
		}
	}
	return Station{}, false
}

func (p *Plugin) begin(s Station) error {
	p.tried++
	if err := p.m.start(s.URL); err != nil {
		p.st.State, p.st.Station, p.st.Name = "stopped", "", ""
		p.st.Warning = plain(err)
		p.changed()
		return err
	}
	p.st.State, p.st.Station, p.st.Name = "starting", s.ID, s.Name
	p.since, p.quiet, p.probed = p.now(), 0, false
	p.changed()
	return nil
}

// Stop: nothing plays.
func (p *Plugin) Stop() error {
	p.st.Asked = "stopped"
	err := p.m.stop()
	p.st.State, p.st.Station, p.st.Name = "stopped", "", ""
	if err != nil {
		p.st.Warning = plain(err)
	}
	p.changed()
	return err
}

// now is its clock: the last tick's time (before its first tick, the host's).
func (p *Plugin) now() time.Time {
	if p.clock.IsZero() {
		return p.H.Now()
	}
	return p.clock
}

// Tick watches a station starting, and one playing.
func (p *Plugin) Tick(now time.Time) {
	p.clock = now
	switch p.st.State {
	case "starting":
		st, err := p.m.status()
		switch {
		case err != nil:
			p.playerGone(err)
		case st.failed != "":
			p.silent(&StationError{Why: "did not play"})
		case st.sounding():
			p.st.State, p.since = "playing", now
			p.changed()
		case st.state == "stop":
			p.silent(&StationError{Why: "stopped at once"})
		case now.Sub(p.since) >= Settle:
			p.silent(&StationError{Why: "gave no sound in " + strconv.Itoa(int(Settle.Seconds())) + " seconds"})
		}
	case "playing":
		if now.Sub(p.since) < Watch {
			return
		}
		p.since = now
		st, err := p.m.status()
		if err != nil {
			p.playerGone(err)
			return
		}
		stalled := st.hasElapsed && p.probed && st.elapsed <= p.elapsed
		p.elapsed, p.probed = st.elapsed, st.hasElapsed
		if st.failed == "" && st.sounding() && !stalled {
			p.quiet = 0
			return
		}
		if st.failed != "" || st.state != "play" {
			p.silent(&StationError{Why: "stopped playing"})
			return
		}
		if p.quiet++; p.quiet >= 2 {
			p.silent(&StationError{Why: "went quiet"})
		}
	}
}

// silent: the station gives no sound. It is set aside; the person's own pick is warned and stopped (not swapped);
// a station "next" reached gives way to the one after it, silently.
func (p *Plugin) silent(e *StationError) {
	id, name := p.st.Station, p.st.Name
	p.aside[id] = true
	if !p.pick && p.tried < len(p.stations) {
		p.onward(id)
		return
	}
	p.m.stop()
	p.st.State, p.st.Station, p.st.Name, p.st.Asked = "stopped", "", "", "stopped"
	p.st.Warning = name + ": " + plain(e) + ". Choose another station."
	p.changed()
}

// playerGone: the player itself failed; no station is set aside, and the warning names the player.
func (p *Plugin) playerGone(err error) {
	p.st.State, p.st.Station, p.st.Name = "stopped", "", ""
	p.st.Warning = plain(err) + "."
	p.changed()
}

// plain is an error in plain words: a station's or the player's, never an address, a code or a decoder's message.
func plain(err error) string {
	var se *StationError
	var pe *PlayerError
	switch {
	case errors.As(err, &se):
		return "the station " + se.Why
	case errors.As(err, &pe):
		return "The player " + pe.Why
	}
	return "The radio could not do it"
}

// Snapshot is its state now.
func (p *Plugin) Snapshot() State { return p.st }
