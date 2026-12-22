package plugin

// Its player: a Music Player Daemon by its text protocol, over the socket Nina gives for the service its plugin.yaml
// names (`service://mpd`, `Frame: line`, `Pull: yes`: an exchange inside one call). Ported from nina-core music/mpd.go
// (Apache-2.0, NOTICE): the command list, OK and ACK, the status read; without its mixer (the car's audio service
// sets levels; mpd plays at full scale) and its pause for her voice (the audio service's, or her own on a host).

import (
	"errors"
	"strconv"
	"strings"
)

// Wait is how long one answer of mpd is waited for (ms).
const Wait = 800 // under the audio service's 1 s to pause: an event waits for a call stuck on mpd

// PlayerError is the player's own failure (not reached, not an MPD, refused): it says nothing of the station.
type PlayerError struct{ Why string }

func (e *PlayerError) Error() string { return "the player " + e.Why }

// StationError is a station that gives no sound (dead, refused, silent): the station's fault, not the player's.
type StationError struct{ Why string }

func (e *StationError) Error() string { return "the station " + e.Why }

// mpd is its connection: one pulled socket, opened when first needed and again after it closed.
type mpd struct {
	h    Host
	id   uint32
	open bool
}

const spec = "service://mpd\n\nFrame: line\nPull: yes\n"

func (m *mpd) connect() error {
	if m.open {
		return nil
	}
	id, err := m.h.SockOpen(spec)
	if err != nil {
		return &PlayerError{Why: "is not set up here"}
	}
	m.id = id
	kind, _, err := m.h.SockRecv(id, Wait)
	if err != nil || kind != KindOpen {
		m.h.SockClose(id)
		return &PlayerError{Why: "is not reachable"}
	}
	kind, hello, err := m.h.SockRecv(id, Wait)
	if err != nil || kind != KindFrame || !strings.HasPrefix(hello, "OK MPD") {
		m.h.SockClose(id)
		return &PlayerError{Why: "is not a music player"}
	}
	m.open = true
	return nil
}

func (m *mpd) drop() {
	if m.open {
		m.h.SockClose(m.id)
	}
	m.open = false
}

// exchange sends the commands as one command list and returns the lines answered before its OK. An ACK is the
// player's refusal; a closed socket is tried once more on a new one (mpd closes an idle connection).
func (m *mpd) exchange(cmds ...string) ([]string, error) {
	for attempt := 0; ; attempt++ {
		lines, err, retry := m.once(cmds)
		if err == nil || !retry || attempt == 1 {
			return lines, err
		}
	}
}

func (m *mpd) once(cmds []string) ([]string, error, bool) {
	if err := m.connect(); err != nil {
		return nil, err, false
	}
	send := append(append([]string{"command_list_begin"}, cmds...), "command_list_end")
	for _, c := range send {
		if err := m.h.SockSend(m.id, c); err != nil {
			m.drop()
			return nil, &PlayerError{Why: "is not reachable"}, true
		}
	}
	var got []string
	for {
		kind, line, err := m.h.SockRecv(m.id, Wait)
		switch {
		case err != nil:
			m.drop()
			return nil, &PlayerError{Why: "did not answer"}, false
		case kind == KindClosed:
			m.open = false
			return nil, &PlayerError{Why: "is not reachable"}, true
		case kind != KindFrame:
			continue
		case strings.HasPrefix(line, "ACK"):
			return nil, &PlayerError{Why: "refused it"}, false
		case line == "OK":
			return got, nil, false
		}
		got = append(got, line)
	}
}

// quote is an MPD argument: in double quotes, its quotes and backslashes escaped.
func quote(s string) (string, error) {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f { // a newline is a second command in a line protocol: nothing is sent
			return "", errors.New("a control character in an mpd argument")
		}
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`, nil
}

// status is what the radio reads of mpd's status.
type status struct {
	state, bitrate, audio, failed string
	elapsed                       float64
	hasElapsed                    bool
}

// sounding: playing and decoding (a bitrate above 0, or the audio's format).
func (s status) sounding() bool {
	return s.state == "play" && ((s.bitrate != "" && s.bitrate != "0") || s.audio != "")
}

func (m *mpd) status() (status, error) {
	lines, err := m.exchange("status")
	if err != nil {
		return status{}, err
	}
	var st status
	for _, l := range lines {
		k, v, _ := strings.Cut(l, ": ")
		switch k {
		case "state":
			st.state = v
		case "bitrate":
			st.bitrate = v
		case "audio":
			st.audio = v
		case "error":
			st.failed = v
		case "elapsed":
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				st.elapsed, st.hasElapsed = f, true
			}
		}
	}
	return st, nil
}

// start queues the station's stream alone and plays it; whether it is heard is the tick's to watch.
func (m *mpd) start(url string) error {
	arg, err := quote(url)
	if err != nil {
		return err
	}
	// clear empties the player's whole queue: one plugin per playing service (ivx-controller's ruling on
	// s-5a657c06), so the queue is the radio's alone. A second plugin that wants mpd needs a service of its own.
	_, err = m.exchange("clearerror", "clear", "add "+arg, "play 0")
	return err
}

func (m *mpd) stop() error {
	_, err := m.exchange("stop")
	return err
}
