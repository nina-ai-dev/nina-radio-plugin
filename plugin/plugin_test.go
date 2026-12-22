package plugin

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeMPD answers mpd's protocol as the module's socket would carry it: an open event, the greeting, a command list's
// lines and OK. A station's behaviour is by its URL's last word: plays, dead (an error once played), silent (plays
// with no bitrate), stops (stops at once), quiet (plays, then no bitrate after two readings).
type fakeMPD struct {
	down     bool // nothing listening: the socket closes at once
	refuse   bool // the service is not placed here: sock_open refused
	url      string
	state    string
	statuses int
	queue    []event
	list     []string
	inList   bool
	heard    []string
	opened   int
	now      time.Time
	told     []State
	audio    *fakeAudio // nil: her home, no audio service
	// slowStart: the next start's answer is held back (mpd opening a first https station under load), and every
	// answer after it too, as mpd answers a connection in order; late() gives them. ackStart: that answer is an ACK.
	slowStart, ackStart bool
	held                []event
}

// late: mpd is done with what held it: the held answers arrive, in order.
func (f *fakeMPD) late() { f.queue, f.held = append(f.queue, f.held...), nil }

// fakeAudio is the audio facility as the plugin host's client answers it.
type fakeAudio struct {
	turn  string // focus's answer: granted, waiting, delayed, denied
	ops   []string
	stuck bool // the service does not answer
}

func (f *fakeMPD) Audio(op, arg string) (string, error) {
	if f.audio == nil {
		return "", errors.New("audio: " + noService)
	}
	if f.audio.stuck {
		return "", errors.New("audio: the audio service did not answer focus")
	}
	f.audio.ops = append(f.audio.ops, strings.TrimSpace(op+" "+arg))
	if op == "focus" {
		return `{"state":"` + f.audio.turn + `"}`, nil
	}
	return "{}", nil
}

type event struct {
	kind int
	data string
}

func (f *fakeMPD) SockOpen(spec string) (uint32, error) {
	if spec != "service://mpd\n\nFrame: line\nPull: yes\n" {
		return 0, errors.New("unexpected spec " + spec)
	}
	if f.refuse {
		return 0, errors.New("sock_open: no service mpd here")
	}
	f.opened++
	if f.down {
		f.queue = []event{{KindClosed, "not reached"}}
	} else {
		f.queue = []event{{KindOpen, ""}, {KindFrame, "OK MPD 0.23.5"}}
	}
	return uint32(f.opened), nil
}

func (f *fakeMPD) SockSend(id uint32, line string) error {
	switch line {
	case "command_list_begin":
		f.inList, f.list = true, nil
	case "command_list_end":
		f.inList = false
		f.run()
	default:
		f.list = append(f.list, line)
	}
	return nil
}

func (f *fakeMPD) run() {
	start := false
	for _, c := range f.list {
		start = start || c == "play 0"
	}
	if start && f.slowStart {
		f.slowStart = false
		q := f.queue
		f.queue = nil
		f.runList()
		if f.ackStart {
			f.queue = []event{{KindFrame, "ACK [50@0] {add} refused"}}
		}
		f.queue, f.held = q, append(f.held, f.queue...)
		return
	}
	if len(f.held) > 0 {
		q := f.queue
		f.queue = nil
		f.runList()
		f.queue, f.held = q, append(f.held, f.queue...)
		return
	}
	f.runList()
}

func (f *fakeMPD) runList() {
	var out []event
	for _, c := range f.list {
		f.heard = append(f.heard, c)
		switch {
		case c == "clearerror", c == "clear", c == "play 0":
			if c == "play 0" {
				f.state, f.statuses = "play", 0
			}
		case strings.HasPrefix(c, "add "):
			f.url = strings.Trim(c[4:], `"`)
		case c == "stop":
			f.state = "stop"
		case c == "status":
			f.statuses++
			out = append(out, f.status()...)
		default:
			f.queue = append(f.queue, event{KindFrame, `ACK [5@0] {} unknown command`})
			return
		}
	}
	f.queue = append(append(f.queue, out...), event{KindFrame, "OK"})
}

func (f *fakeMPD) status() []event {
	kind := f.url[strings.LastIndex(f.url, "/")+1:]
	line := func(s string) event { return event{KindFrame, s} }
	if f.state != "play" {
		return []event{line("state: " + f.state)}
	}
	switch kind {
	case "dead":
		return []event{line("state: stop"), line("error: Failed to decode http://x/dead")}
	case "silent":
		return []event{line("state: play"), line("bitrate: 0")}
	case "stops":
		return []event{line("state: stop")}
	case "quiet":
		if f.statuses > 2 {
			return []event{line("state: play"), line("bitrate: 0"), line("elapsed: 5.0")}
		}
	}
	return []event{line("state: play"), line("bitrate: 128"), line("elapsed: " + string(rune('0'+f.statuses)) + ".0")}
}

func (f *fakeMPD) SockRecv(id uint32, wait uint32) (int, string, error) {
	if len(f.queue) == 0 {
		return 0, "", errors.New("timeout")
	}
	e := f.queue[0]
	f.queue = f.queue[1:]
	return e.kind, e.data, nil
}

func (f *fakeMPD) SockClose(id uint32) {}

func (f *fakeMPD) Tell(action string, arg []byte) error {
	var e struct {
		Kind string
		Data struct {
			Revision int
			State    string
		}
	}
	if err := json.Unmarshal(arg, &e); err != nil || e.Kind != "radio_state" {
		return errors.New("not a radio_state event: " + string(arg))
	}
	f.told = append(f.told, State{Revision: e.Data.Revision, State: e.Data.State})
	return nil
}

// JSON is Nina's json facility, for one level: a string member unquoted, anything else as its JSON.
func (f *fakeMPD) JSON(doc []byte, path string, out []byte) (int, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(doc, &m); err != nil {
		return 0, err
	}
	v, ok := m[path]
	if !ok {
		return 0, errors.New("missing")
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		return copy(out, s), nil
	}
	return copy(out, v), nil
}

func (f *fakeMPD) Log(string)     {}
func (f *fakeMPD) Now() time.Time { return f.now }

// a radio whose list is these stations (name → url kind).
func radio(t *testing.T, f *fakeMPD, kinds ...string) *Plugin {
	t.Helper()
	f.now = time.Unix(1_800_000_000, 0)
	p := &Plugin{H: f}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	if len(kinds) > 0 {
		p.stations = nil
		for i, k := range kinds {
			id := string(rune('a' + i))
			p.stations = append(p.stations, Station{ID: id, Name: "Station " + strings.ToUpper(id), URL: "http://x/" + k})
		}
	}
	return p
}

// ticks advances its clock a second at a time, n times.
func ticks(p *Plugin, f *fakeMPD, n int) {
	for i := 0; i < n; i++ {
		f.now = f.now.Add(time.Second)
		p.Tick(f.now)
	}
}

// A station played is heard only when the player decodes it: starting, then playing; stopped, nothing plays. Its
// state carries a revision that grows and its start's id. CONTROL: no station by that name is an error and nothing plays.
func TestAStationPlaysWhenItIsHeard(t *testing.T) {
	f := &fakeMPD{}
	p := radio(t, f, "plays", "plays")
	if err := p.Play("Station A"); err != nil {
		t.Fatal(err)
	}
	if s := p.Snapshot(); s.State != "starting" || s.Station != "a" || s.Asked != "playing" {
		t.Fatalf("after play: %+v", s)
	}
	ticks(p, f, 1)
	s := p.Snapshot()
	if s.State != "playing" || s.Warning != "" || s.Start == "" {
		t.Fatalf("after a tick: %+v", s)
	}
	want := []string{"clearerror", "clear", `add "http://x/plays"`, "play 0", "status"}
	if strings.Join(f.heard, "|") != strings.Join(want, "|") {
		t.Fatalf("mpd heard %q", f.heard)
	}
	rev := s.Revision
	p.Stop()
	if s := p.Snapshot(); s.State != "stopped" || s.Asked != "stopped" || s.Revision <= rev || f.state != "stop" {
		t.Fatalf("after stop: %+v (mpd %s)", s, f.state)
	}
	if len(f.told) != p.Snapshot().Revision || f.told[len(f.told)-1].State != "stopped" {
		t.Fatalf("%d events told for revision %d", len(f.told), p.Snapshot().Revision)
	}
	if err := p.Play("Nonexistent FM"); err == nil || f.state != "stop" {
		t.Fatalf("an unknown station: %v, mpd %s", err, f.state)
	}
}

// The person's own pick that gives no sound is warned and set aside, not swapped for another (the user, 2026-12-06),
// for each way a station fails: dead, silent past its settle, stopped at once. The warning is plain: no address, no
// decoder's message. CONTROL: the station after it, which plays, was not started.
func TestThePersonsSilentPickIsWarnedNotSwapped(t *testing.T) {
	for kind, why := range map[string]string{"dead": "did not play", "silent": "gave no sound in 8 seconds",
		"stops": "stopped at once"} {
		f := &fakeMPD{}
		p := radio(t, f, kind, "plays")
		p.Play("a")
		ticks(p, f, 9)
		s := p.Snapshot()
		if s.State != "stopped" || s.Asked != "stopped" || !strings.Contains(s.Warning, why) ||
			!strings.HasPrefix(s.Warning, "Station A: ") {
			t.Fatalf("%s: %+v", kind, s)
		}
		if strings.Contains(s.Warning, "http") || strings.Contains(s.Warning, "decode") {
			t.Fatalf("%s: the warning is not plain: %q", kind, s.Warning)
		}
		if strings.Contains(strings.Join(f.heard, "|"), "x/plays") {
			t.Fatalf("%s: another station was started: %q", kind, f.heard)
		}
		if !strings.Contains(string(p.stationsJSON()), `"id":"a","name":"Station A","aside":true`) {
			t.Fatalf("%s: not set aside: %s", kind, p.stationsJSON())
		}
	}
}

// "Next" gives way silently past a station that will not play, and never brings back the one it left (dead_test).
// CONTROL: with nothing playing, next is an error and nothing plays.
func TestNextGivesWayPastADeadStationAndNeverBack(t *testing.T) {
	f := &fakeMPD{}
	p := radio(t, f, "plays", "dead", "plays")
	if err := p.Next(); err == nil {
		t.Fatal("next with nothing playing")
	}
	p.Play("a")
	ticks(p, f, 1)
	if err := p.Next(); err != nil {
		t.Fatal(err)
	}
	ticks(p, f, 2)
	s := p.Snapshot()
	if s.State != "playing" || s.Station != "c" || s.Warning != "" {
		t.Fatalf("next past the dead one: %+v", s)
	}
	// from c, next skips b (set aside) and reaches a: a is not the station just left
	p.Next()
	ticks(p, f, 1)
	if s := p.Snapshot(); s.State != "playing" || s.Station != "a" {
		t.Fatalf("next from c: %+v", s)
	}
	// a list of the one playing and a dead one: next tries the dead one, which gives way to nothing, since the one
	// just left is never brought back; she says so
	f2 := &fakeMPD{}
	p2 := radio(t, f2, "plays", "dead")
	p2.Play("a")
	ticks(p2, f2, 1)
	p2.Next()
	ticks(p2, f2, 2)
	if s := p2.Snapshot(); s.State != "stopped" || !strings.Contains(s.Warning, "No other station") ||
		strings.Count(strings.Join(f2.heard, "|"), "x/plays") != 1 {
		t.Fatalf("next back to the one left: %+v %q", s, f2.heard)
	}
}

// A player that is not there sets no station aside and the warning names the player (radio_test); one not placed
// here says so. CONTROL: once it is back, the same station plays.
func TestAPlayerThatIsNotThereSetsNoStationAside(t *testing.T) {
	f := &fakeMPD{down: true}
	p := radio(t, f, "plays")
	err := p.Play("a")
	if err == nil || !strings.Contains(p.Snapshot().Warning, "The player is not reachable") {
		t.Fatalf("down: %v %+v", err, p.Snapshot())
	}
	if strings.Contains(string(p.stationsJSON()), "aside") {
		t.Fatalf("a station was set aside for the player's fault: %s", p.stationsJSON())
	}
	f2 := &fakeMPD{refuse: true}
	p2 := radio(t, f2, "plays")
	if p2.Play("a"); !strings.Contains(p2.Snapshot().Warning, "not set up here") {
		t.Fatalf("not placed: %+v", p2.Snapshot())
	}
	f.down = false
	if err := p.Play("a"); err != nil {
		t.Fatal(err)
	}
	ticks(p, f, 1)
	if p.Snapshot().State != "playing" {
		t.Fatalf("back: %+v", p.Snapshot())
	}
}

// A station that goes quiet while playing: the watch's second reading without sound is a station gone quiet, the
// person's pick warned (radio_test). CONTROL: one reading without sound is not yet.
func TestTheWatchHearsAStationGoQuiet(t *testing.T) {
	f := &fakeMPD{}
	p := radio(t, f, "quiet")
	p.Play("a")
	ticks(p, f, 1+4) // playing; one watch: sound
	if p.Snapshot().State != "playing" {
		t.Fatalf("%+v", p.Snapshot())
	}
	ticks(p, f, 4) // a reading without sound
	if p.Snapshot().State != "playing" {
		t.Fatalf("one quiet reading stopped it: %+v", p.Snapshot())
	}
	ticks(p, f, 4)
	if s := p.Snapshot(); s.State != "stopped" || !strings.Contains(s.Warning, "went quiet") {
		t.Fatalf("two quiet readings: %+v", s)
	}
}

// A station's name without its generic words names it ("Play Radio Swiss Jazz" heard as "Swiss Jazz").
// CONTROL: a genre's word is no station's name.
func TestAStationsNameWithoutItsGenericWordsNamesIt(t *testing.T) {
	list := Stations
	for _, words := range []string{"Swiss Jazz", "the radio swiss jazz", "Radio Swiss Jazz!", "swiss-jazz"} {
		if s, ok := byName(list, words); !ok && words != "swiss-jazz" || ok && s.ID != "swiss-jazz" {
			t.Fatalf("%q: %v %v", words, s, ok)
		}
	}
	if _, ok := byName(list, "jazz"); ok {
		t.Fatal("a genre named a station")
	}
}

// Its tools and routes answer with the state (its revision), the list never carries an address, and a refusal is in
// words. CONTROL: an unknown route is 404, a play with no station 400.
func TestToolsAndRoutesCarryTheRevision(t *testing.T) {
	f := &fakeMPD{}
	p := radio(t, f)
	out, err := p.Tool("radio_stations", nil)
	if err != nil || strings.Contains(out, "http") || !strings.Contains(out, `"revision":0`) {
		t.Fatalf("stations: %s %v", out, err)
	}
	out, err = p.Tool("radio_play", []byte(`{"station": "Swiss Jazz"}`))
	if err != nil || !strings.Contains(out, `"station":"swiss-jazz"`) || !strings.Contains(out, `"revision":1`) {
		t.Fatalf("play: %s %v", out, err)
	}
	if code, b := p.UI("GET", "/ui/state", nil); code != 200 || !strings.Contains(string(b), `"state":"starting"`) {
		t.Fatalf("state: %d %s", code, b)
	}
	if code, _ := p.UI("GET", "/ui/nothing", nil); code != 404 {
		t.Fatalf("unknown route: %d", code)
	}
	if code, _ := p.UI("POST", "/ui/play", []byte(`{}`)); code != 400 {
		t.Fatalf("play with no station: %d", code)
	}
	if code, b := p.UI("POST", "/ui/stop", nil); code != 200 || !strings.Contains(string(b), `"state":"stopped"`) {
		t.Fatalf("stop: %d %s", code, b)
	}
}

// Its JSON is valid and escaped, whatever a name carries (its own writer: no encoding/json in the module).
func TestItsJSONIsValid(t *testing.T) {
	st := State{Revision: 3, Start: "x", State: "stopped", Asked: "stopped", Warning: "a \"quote\", a \\ and\na line\x01"}
	var back map[string]any
	if err := json.Unmarshal(st.JSON(), &back); err != nil || back["warning"] != st.Warning || back["revision"] != 3.0 {
		t.Fatalf("%s: %v %v", st.JSON(), back, err)
	}
	f := &fakeMPD{}
	p := radio(t, f)
	var list map[string]any
	if err := json.Unmarshal(p.stationsJSON(), &list); err != nil || len(list["stations"].([]any)) != len(Stations) {
		t.Fatalf("%s: %v", p.stationsJSON(), err)
	}
}

// quote is the one place a string becomes an mpd command: quotes and backslashes escaped, and a control character
// refused, since in a line protocol a newline is a second command. CONTROL: a stream with a newline sends nothing.
func TestQuoteEscapesAndRefusesControlCharacters(t *testing.T) {
	for in, want := range map[string]string{`http://x/a`: `"http://x/a"`, `a"b`: `"a\"b"`, `a\b`: `"a\\b"`,
		`\"`: `"\\\""`, "ünï": `"ünï"`} {
		if got, err := quote(in); err != nil || got != want {
			t.Fatalf("quote(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"a\nstop", "a\rb", "a\tb", "a\x00b", "a\x7fb"} {
		if got, err := quote(in); err == nil {
			t.Fatalf("quote(%q) = %q: not refused", in, got)
		}
	}
	f := &fakeMPD{}
	p := radio(t, f)
	p.stations = []Station{{ID: "evil", Name: "Evil", URL: "http://x/plays\nclear"}}
	if err := p.Play("evil"); err == nil || len(f.heard) != 0 {
		t.Fatalf("a stream with a newline: %v, mpd heard %q", err, f.heard)
	}
}

func (f *fakeMPD) ops() string { return strings.Join(f.audio.ops, "|") }

// In the car its turn is asked first: granted, it starts at once and tells the service it plays once heard; the
// person's stop tells stopped and gives the turn back. At home (no audio service, CONTROL) nothing is asked.
func TestItAsksForItsTurnInTheCar(t *testing.T) {
	f := &fakeMPD{audio: &fakeAudio{turn: "granted"}}
	p := radio(t, f, "ok", "ok")
	if err := p.Play("a"); err != nil || p.st.State != "starting" {
		t.Fatalf("play: %v %s", err, p.st.State)
	}
	ticks(p, f, 1)
	if p.st.State != "playing" {
		t.Fatalf("not heard: %s", p.st.State)
	}
	p.Stop()
	if got := f.ops(); got != "focus|intent playing|intent stopped|release" {
		t.Fatalf("the service was told %s", got)
	}
	h := &fakeMPD{}
	q := radio(t, h, "ok")
	if err := q.Play("a"); err != nil || q.st.State != "starting" || !q.unmanaged {
		t.Fatalf("at home: %v %s", err, q.st.State)
	}
	ticks(q, h, 1)
	q.Stop()
	if q.st.State != "stopped" {
		t.Fatal(q.st.State)
	}
}

// Not given at once, it waits (state waiting, the station named, nothing sent to the player) and starts when told
// granted; refused, or the service silent, nothing plays and the warning says why.
func TestItWaitsForItsTurnAndIsToldWhy(t *testing.T) {
	f := &fakeMPD{audio: &fakeAudio{turn: "waiting"}}
	p := radio(t, f, "ok", "ok")
	p.Play("a")
	if p.st.State != "waiting" || p.st.Station != "a" || len(f.heard) != 0 {
		t.Fatalf("waiting: %+v heard %v", p.st, f.heard)
	}
	p.AudioEvent([]byte(`{"event":"granted"}`))
	if p.st.State != "starting" || f.url != "http://x/ok" {
		t.Fatalf("granted: %+v", p.st)
	}

	d := &fakeMPD{audio: &fakeAudio{turn: "denied"}}
	q := radio(t, d, "ok")
	if err := q.Play("a"); err == nil || q.st.State != "stopped" || q.st.Warning != "Another source is playing." || len(d.heard) != 0 {
		t.Fatalf("denied: %v %+v", err, q.st)
	}
	q.Stop() // a refused turn is not held: nothing given back
	if d.ops() != "focus" {
		t.Fatalf("after a refusal the service was told %s", d.ops())
	}
	s := &fakeMPD{audio: &fakeAudio{stuck: true}}
	r := radio(t, s, "ok")
	if err := r.Play("a"); err == nil || r.st.State != "stopped" || r.st.Warning != "The car's audio did not answer." {
		t.Fatalf("no answer: %v %+v", err, r.st)
	}
}

// Paused by the audio service, a live station is stopped (state paused, station and the person's wish kept, no
// intent told back) and
// started again when resumed with resume true; resumed without it, it stays stopped and gives its turn back. A duck
// changes nothing. Lost: stopped, the service's words as its warning.
func TestPausedStoppedThenStartedAgain(t *testing.T) {
	f := &fakeMPD{audio: &fakeAudio{turn: "granted"}}
	p := radio(t, f, "ok", "ok")
	p.Play("b")
	ticks(p, f, 1)
	p.AudioEvent([]byte(`{"event":"ducked","on":true}`))
	if p.st.State != "playing" {
		t.Fatalf("a duck: %s", p.st.State)
	}
	p.AudioEvent([]byte(`{"event":"paused"}`))
	if p.st.State != "paused" || p.st.Station != "b" || p.st.Asked != "playing" || f.state != "stop" {
		t.Fatalf("paused: %+v mpd %s", p.st, f.state)
	}
	p.AudioEvent([]byte(`{"event":"resumed","resume":true}`))
	if p.st.State != "starting" || f.state != "play" || f.url != "http://x/ok" {
		t.Fatalf("resumed: %+v", p.st)
	}
	ticks(p, f, 1)
	p.AudioEvent([]byte(`{"event":"paused"}`))
	p.AudioEvent([]byte(`{"event":"resumed","resume":false}`))
	// The service's pause is told no intent back: "paused" is the person's own, and a Restored after it says not to
	// resume (ivx-plugin, ivx-hmi 4755366).
	if p.st.State != "stopped" || f.ops() != "focus|intent playing|intent playing|intent stopped|release" {
		t.Fatalf("resumed without resume: %+v %s", p.st, f.ops())
	}
	p.Play("a")
	ticks(p, f, 1)
	p.AudioEvent([]byte(`{"event":"lost","why":"Another source is playing."}`))
	if p.st.State != "stopped" || p.st.Warning != "Another source is playing." || f.state != "stop" || p.held {
		t.Fatalf("lost: %+v", p.st)
	}
}

// "next" past a station that gives no sound tells the service the source changed, keeps its turn, and tells playing
// once one is heard; the person's silent pick lets the turn go.
func TestNextKeepsItsTurnASilentPickGivesItBack(t *testing.T) {
	f := &fakeMPD{audio: &fakeAudio{turn: "granted"}}
	p := radio(t, f, "ok", "dead", "ok")
	p.Play("a")
	ticks(p, f, 1)
	p.Next()
	ticks(p, f, 3)
	if p.st.State != "playing" || p.st.Station != "c" {
		t.Fatalf("next: %+v", p.st)
	}
	if got := f.ops(); got != "focus|intent playing|intent source_changed|intent source_changed|intent playing" {
		t.Fatalf("next told %s", got)
	}
	g := &fakeMPD{audio: &fakeAudio{turn: "granted"}}
	q := radio(t, g, "dead")
	q.Play("a")
	ticks(q, g, 2)
	if q.st.State != "stopped" || g.ops() != "focus|intent stopped|release" {
		t.Fatalf("a silent pick: %+v %s", q.st, g.ops())
	}
}

// A start mpd answers late (a first https station under load: ivx-plugin, s-231e13df step 5, "The player did not
// answer." while mpd played on, muted) is under way, not failed: starting, no warning, the person's wish kept; its
// late answer and the statuses behind it are read in order, and it plays. A stop sent behind a late start is mpd's
// next command. A start whose late answer is an ACK is the station's refusal. CONTROL: an mpd that never answers is
// the player's fault after Settle, and no station is set aside for it.
func TestALateStartIsUnderWayNotFailed(t *testing.T) {
	f := &fakeMPD{audio: &fakeAudio{turn: "granted"}, slowStart: true}
	p := radio(t, f, "ok", "ok")
	if err := p.Play("a"); err != nil || p.st.State != "starting" || p.st.Warning != "" || p.st.Asked != "playing" {
		t.Fatalf("a late start: %v %+v", err, p.st)
	}
	ticks(p, f, 2)
	if p.st.State != "starting" {
		t.Fatalf("while mpd opens it: %+v", p.st)
	}
	f.late()
	ticks(p, f, 1)
	if p.st.State != "playing" || p.st.Station != "a" {
		t.Fatalf("after its late answer: %+v", p.st)
	}

	f = &fakeMPD{audio: &fakeAudio{turn: "granted"}, slowStart: true}
	p = radio(t, f, "ok", "ok")
	p.Play("a")
	if err := p.Stop(); err != nil || p.st.State != "stopped" {
		t.Fatalf("a stop behind a late start: %v %+v", err, p.st)
	}
	f.late()
	if h := strings.Join(f.heard, " "); !strings.HasSuffix(h, "play 0 stop") || f.state != "stop" {
		t.Fatalf("mpd heard %s, is %s", h, f.state)
	}

	f = &fakeMPD{audio: &fakeAudio{turn: "granted"}, slowStart: true, ackStart: true}
	p = radio(t, f, "ok", "ok")
	p.Play("a")
	ticks(p, f, 1)
	f.late()
	ticks(p, f, 1)
	if p.st.State != "stopped" || !p.aside["a"] || !strings.Contains(p.st.Warning, "Station A") {
		t.Fatalf("a late refusal: %+v aside %v", p.st, p.aside)
	}

	f = &fakeMPD{audio: &fakeAudio{turn: "granted"}, slowStart: true}
	p = radio(t, f, "ok", "ok")
	p.Play("a")
	ticks(p, f, int(Settle/time.Second)+1)
	if p.st.State != "stopped" || p.st.Warning != "The player did not answer." || p.aside["a"] {
		t.Fatalf("an mpd that never answers: %+v aside %v", p.st, p.aside)
	}
}
