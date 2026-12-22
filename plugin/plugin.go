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
	// Audio is the audio facility (ABI.md audio): focus, release, intent, state. Where there is no audio service (her
	// home: Nina's own process) it refuses with noService, and the radio plays as it asks.
	Audio(op, arg string) (string, error)
}

// noService: the audio facility's refusal where nothing manages the sound.
const noService = "no audio service here"

// State is what the radio says of itself (every answer and event).
type State struct {
	Revision int    // counts each change within a start
	Start    string // this start's id
	State    string // stopped, waiting (asked, its turn not given yet), starting, playing, paused (by the audio service, back by itself)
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

	unmanaged bool     // no audio service (her home): it plays as it is asked
	held      bool     // its turn asked of the audio service and not given back
	want      *Station // the station to start once its turn is given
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
	return p.ask(s)
}

// ask asks the audio service for its turn, then plays s: at once when given, when told (granted) while it waits;
// refused: nothing plays and the warning says why.
func (p *Plugin) ask(s Station) error {
	turn, err := p.focus()
	if err != nil {
		p.st.State, p.st.Station, p.st.Name, p.st.Asked = "stopped", "", "", "stopped"
		p.st.Warning = "The car's audio did not answer."
		p.changed()
		return err
	}
	p.held = turn != "denied"
	switch turn {
	case "granted":
		return p.begin(s)
	case "denied":
		p.st.State, p.st.Station, p.st.Name, p.st.Asked = "stopped", "", "", "stopped"
		p.st.Warning = "Another source is playing."
		p.changed()
		return errors.New("another source is playing")
	}
	p.want = &s
	p.st.State, p.st.Station, p.st.Name = "waiting", s.ID, s.Name
	p.changed()
	return nil
}

// focus is its turn as the audio service answers: granted, waiting, delayed or denied; granted where there is none.
func (p *Plugin) focus() (string, error) {
	if p.unmanaged {
		return "granted", nil
	}
	out, err := p.H.Audio("focus", "")
	if err != nil {
		if strings.Contains(err.Error(), noService) {
			p.unmanaged = true
			return "granted", nil
		}
		return "", err
	}
	var b [16]byte
	n, err := p.H.JSON([]byte(out), "state", b[:])
	if err != nil {
		return "", err
	}
	return string(b[:n]), nil
}

// tellAudio tells the audio service what it does (an intent, a release); not where there is none. Its refusal is
// logged: the sound is the service's to mute.
func (p *Plugin) tellAudio(op, arg string) {
	if p.unmanaged || !p.held {
		return
	}
	if _, err := p.H.Audio(op, arg); err != nil {
		p.H.Log("audio " + op + ": " + err.Error())
	}
}

// letGo: nothing plays now: the audio service is told so and its turn given back.
func (p *Plugin) letGo() {
	p.tellAudio("intent", "stopped")
	p.tellAudio("release", "")
	p.held, p.want = false, nil
}

// Next is the list's next station after the one playing (or the last), past stations set aside; one that will not
// play gives way silently to the one after it, never back to the one left.
func (p *Plugin) Next() error {
	if p.st.Station == "" {
		return errors.New("nothing is playing")
	}
	p.left, p.pick, p.tried = p.st.Station, false, 0
	p.st.Asked, p.st.Warning = "playing", ""
	if p.want != nil { // still waiting for its turn: the next station waits instead
		s, ok := p.after(p.st.Station)
		if !ok {
			return errors.New("no other station on the list")
		}
		p.want, p.st.Station, p.st.Name = &s, s.ID, s.Name
		p.changed()
		return nil
	}
	return p.onward(p.st.Station)
}

func (p *Plugin) onward(after string) error {
	s, ok := p.after(after)
	if !ok {
		p.st.State, p.st.Station, p.st.Name, p.st.Asked = "stopped", "", "", "stopped"
		p.st.Warning = "No other station on the list would play."
		p.m.stop()
		p.letGo()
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
	if p.st.State == "starting" || p.st.State == "playing" {
		p.tellAudio("intent", "source_changed")
	}
	if err := p.m.start(s.URL); err != nil {
		p.st.State, p.st.Station, p.st.Name = "stopped", "", ""
		p.st.Warning = plain(err)
		p.letGo()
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
	p.letGo()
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
		case err == errBusy && now.Sub(p.since) >= Settle: // mpd never came back: the player's fault, not the station's
			p.m.stop()
			p.playerGone(&PlayerError{Why: "did not answer"})
		case err == errBusy: // still opening the station
		case err != nil:
			p.playerGone(err)
		case st.failed != "":
			p.silent(&StationError{Why: "did not play"})
		case st.sounding():
			p.st.State, p.since = "playing", now
			p.tellAudio("intent", "playing")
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
		if err == errBusy { // no news this round; twice running, the player is gone
			if p.quiet++; p.quiet >= 2 {
				p.m.stop()
				p.playerGone(&PlayerError{Why: "did not answer"})
			}
			return
		}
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
	p.letGo()
	p.st.State, p.st.Station, p.st.Name, p.st.Asked = "stopped", "", "", "stopped"
	p.st.Warning = name + ": " + plain(e) + ". Choose another station."
	p.changed()
}

// playerGone: the player itself failed; no station is set aside, and the warning names the player.
func (p *Plugin) playerGone(err error) {
	p.letGo()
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

// AudioEvent is the audio service's decision (ABI.md: nina_recv kind 7). A live station is stopped when paused and
// started again when resumed: resuming a live stream would play what it buffered.
func (p *Plugin) AudioEvent(ev []byte) {
	var b [16]byte
	n, err := p.H.JSON(ev, "event", b[:])
	if err != nil {
		return
	}
	switch string(b[:n]) {
	case "granted":
		if p.want != nil {
			s := *p.want
			p.want = nil
			p.begin(s)
		}
	case "denied":
		p.held, p.want = false, nil
		p.st.State, p.st.Station, p.st.Name, p.st.Asked = "stopped", "", "", "stopped"
		p.st.Warning = "Another source is playing."
		p.changed()
	case "paused":
		if p.st.State == "starting" || p.st.State == "playing" {
			// Paused by the service: no intent back, since "paused" is the person's own pause to the service, whose
			// Restored then says not to resume (ivx-plugin, ivx-hmi 4755366).
			p.m.stop()
			p.st.State = "paused"
			p.changed()
		}
	case "resumed":
		if p.st.State != "paused" {
			return
		}
		n, _ := p.H.JSON(ev, "resume", b[:])
		if string(b[:n]) == "true" {
			if s, ok := byID(p.stations, p.st.Station); ok {
				p.tried = 0
				p.begin(s)
				return
			}
		}
		p.letGo()
		p.st.State, p.st.Station, p.st.Name, p.st.Asked = "stopped", "", "", "stopped"
		p.changed()
	case "lost", "revoked":
		p.held, p.want = false, nil // its turn is gone already
		if p.st.State != "stopped" {
			p.m.stop()
		}
		w := "Another source is playing."
		var why [160]byte
		if n, err := p.H.JSON(ev, "why", why[:]); err == nil && n > 0 {
			w = string(why[:n])
		}
		p.st.State, p.st.Station, p.st.Name, p.st.Asked, p.st.Warning = "stopped", "", "", "stopped", w
		p.changed()
	}
}

// Snapshot is its state now.
func (p *Plugin) Snapshot() State { return p.st }
