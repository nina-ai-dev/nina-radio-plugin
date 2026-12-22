// Package moduletest runs the radio's built module in Nina's own plugin runtime (nina-live wasmplug), with a fake
// mpd on a unix socket placed as the service its plugin.yaml names: the contract end to end (service://mpd,
// Frame: line, Pull: yes), its tools, its routes, its ticks on her clock.
package moduletest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nina-ai-dev/nina-live/wasmplug"
)

var wasm []byte

// shipped: the module under test is the build the car ships (TinyGo, ivx-controller's decision of 2026-12-22): it
// runs under its manifest's memory limit, and that limit must leave half again of what it settles at. The Go build
// stays as the comparison: the same tests, without the car's limit.
var shipped = os.Getenv("RADIO_SHIPPED") != ""

func TestMain(m *testing.M) {
	if prebuilt := os.Getenv("RADIO_WASM"); prebuilt != "" { // a module built elsewhere (CI's TinyGo build): the same tests on it
		var err error
		if wasm, err = os.ReadFile(prebuilt); err != nil {
			os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(2)
		}
		os.Exit(m.Run())
	}
	dir, _ := os.MkdirTemp("", "nina-radio")
	out := filepath.Join(dir, "nina-radio.wasm")
	cmd := exec.Command("go", "build", "-buildmode=c-shared", "-o", out, "./cmd/nina-radio")
	cmd.Dir = ".."
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		os.Stderr.Write(b)
		os.Exit(2)
	}
	wasm, _ = os.ReadFile(out)
	os.RemoveAll(dir)
	os.Exit(m.Run())
}

// mpd is a fake Music Player Daemon on a unix socket: its greeting, command lists, OK and ACK; a station's behaviour
// by its URL's host (plays, dead, silent). It records every command.
type mpd struct {
	mu    sync.Mutex
	url   string
	state string
	heard []string
	conns int
	// flowing: its elapsed time goes on a second at each status read (a stream that keeps playing for as long as
	// a test ticks); otherwise it stays at 1.0
	flowing bool
	elapsed float64
}

func (f *mpd) serve(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "mpd.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conns++
			f.mu.Unlock()
			go f.conn(c)
		}
	}()
	return "unix://" + path
}

func (f *mpd) conn(c net.Conn) {
	defer c.Close()
	c.Write([]byte("OK MPD 0.23.5\n"))
	r := bufio.NewScanner(c)
	var list []string
	for r.Scan() {
		line := r.Text()
		switch line {
		case "command_list_begin":
			list = nil
			continue
		case "command_list_end":
		default:
			list = append(list, line)
			continue
		}
		var b strings.Builder
		f.mu.Lock()
		for _, cmd := range list {
			f.heard = append(f.heard, cmd)
			switch {
			case strings.HasPrefix(cmd, "add "):
				f.url = strings.Trim(cmd[4:], `"`)
			case cmd == "play 0":
				f.state = "play"
			case cmd == "stop":
				f.state = "stop"
			case cmd == "status":
				b.WriteString(f.status())
			}
		}
		f.mu.Unlock()
		b.WriteString("OK\n")
		c.Write([]byte(b.String()))
	}
}

func (f *mpd) status() string {
	if f.state != "play" {
		return "state: " + f.state + "\n"
	}
	switch {
	case strings.Contains(f.url, "silent"):
		return "state: play\nbitrate: 0\n"
	case strings.Contains(f.url, "dead"):
		return "state: stop\nerror: Failed to decode " + f.url + "\n"
	}
	if f.flowing {
		f.elapsed++
		return fmt.Sprintf("state: play\nbitrate: 128\nelapsed: %.1f\n", f.elapsed)
	}
	return "state: play\nbitrate: 128\nelapsed: 1.0\n"
}

type radio struct {
	p     *wasmplug.Plugin
	now   time.Time
	mu    sync.Mutex
	told  []string
	log   bytes.Buffer
	fake  *mpd
	clock func() time.Time
}

func load(t *testing.T, services map[string]string, audio ...wasmplug.Audio) *radio {
	t.Helper()
	r := &radio{now: time.Unix(1_800_000_000, 0)}
	cfg := wasmplug.Config{Name: "radio", Data: t.TempDir(), Tick: -1, Log: &r.log, Services: services,
		Now: func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now },
		Tell: func(action string, arg []byte) error {
			r.mu.Lock()
			r.told = append(r.told, action+" "+string(arg))
			r.mu.Unlock()
			return nil
		}}
	if len(audio) > 0 { // the car's: its own plugin host, interpreted; the shipped build under its manifest's limit
		cfg.Audio, cfg.Interpret = audio[0], true
		if shipped {
			cfg.MemoryPages = manifestPages(t)
		}
	}
	p, err := wasmplug.Load(context.Background(), wasm, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close(context.Background()) })
	r.p = p
	return r
}

func (r *radio) tool(t *testing.T, name, args string) (map[string]any, error) {
	t.Helper()
	b, err := r.p.Tool(context.Background(), []byte(name), []byte(args))
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s: not JSON: %s", name, b)
	}
	return m, nil
}

func (r *radio) ticks(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		r.mu.Lock()
		r.now = r.now.Add(time.Second)
		r.mu.Unlock()
		if err := r.p.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func (r *radio) state(t *testing.T) map[string]any {
	t.Helper()
	code, b, err := r.p.UI(context.Background(), []byte("GET"), []byte("/ui/state"), nil)
	if err != nil || code != 200 {
		t.Fatalf("/ui/state: %d %s %v", code, b, err)
	}
	var m map[string]any
	json.Unmarshal(b, &m)
	return m
}

// The module plays a station on mpd through the service Nina places for it: its tools, its state with a revision
// on /ui/state and in her events, stopped again; mpd heard exactly the radio's commands.
func TestTheModulePlaysOnItsService(t *testing.T) {
	f := &mpd{}
	r := load(t, map[string]string{"mpd": f.serve(t)})
	list, err := r.tool(t, "radio_stations", `{}`)
	if err != nil || len(list["stations"].([]any)) == 0 || strings.Contains(r.log.String(), "http") {
		t.Fatalf("stations: %v %v", list, err)
	}
	if _, err := r.tool(t, "radio_play", `{"station": "Swiss Jazz"}`); err != nil {
		t.Fatal(err)
	}
	if s := r.state(t); s["state"] != "starting" || s["station"] != "swiss-jazz" {
		t.Fatalf("after play: %v", s)
	}
	r.ticks(t, 1)
	s := r.state(t)
	if s["state"] != "playing" || s["revision"].(float64) != 2 {
		t.Fatalf("after a tick: %v", s)
	}
	if _, err := r.tool(t, "radio_stop", `{}`); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	heard := strings.Join(f.heard, "|")
	f.mu.Unlock()
	want := `clearerror|clear|add "https://stream.srg-ssr.ch/m/rsj/mp3_128"|play 0|status|stop`
	if heard != want {
		t.Fatalf("mpd heard\n %s\nwant\n %s", heard, want)
	}
	r.mu.Lock()
	told := len(r.told)
	last := r.told[len(r.told)-1]
	r.mu.Unlock()
	if told != 3 || !strings.Contains(last, `"kind":"radio_state"`) || !strings.Contains(last, `"revision":3`) {
		t.Fatalf("her events: %d, last %s", told, last)
	}
}

// With no mpd placed here, the module says the player is not set up, in words, and sets no station aside;
// placed but not there, the player is not reachable. CONTROL: placed and there, it plays (above).
func TestNoPlayerIsThePlayersFault(t *testing.T) {
	r := load(t, nil)
	if _, err := r.tool(t, "radio_play", `{"station": "groove-salad"}`); err == nil ||
		!strings.Contains(err.Error(), "not set up here") {
		t.Fatalf("no service: %v", err)
	}
	gone := load(t, map[string]string{"mpd": "unix://" + filepath.Join(t.TempDir(), "none.sock")})
	if _, err := gone.tool(t, "radio_play", `{"station": "groove-salad"}`); err == nil ||
		!strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("not there: %v", err)
	}
	list, _ := gone.tool(t, "radio_stations", `{}`)
	if b, _ := json.Marshal(list); strings.Contains(string(b), "aside") {
		t.Fatalf("a station set aside for the player's fault: %s", b)
	}
}

// A station that gives no sound, through the real runtime and her clock: the person's pick warned and set aside
// after the settle, never swapped. CONTROL: 7 s in, it is still starting.
func TestASilentPickIsWarnedThroughTheRuntime(t *testing.T) {
	f := &mpd{}
	r := load(t, map[string]string{"mpd": f.serve(t)})
	// a station whose stream gives no sound: the list's own, its URL answered as silent by this fake
	f.mu.Lock()
	f.mu.Unlock()
	if _, err := r.tool(t, "radio_play", `{"station": "drone-zone"}`); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.url = "http://silent/"
	f.mu.Unlock()
	r.ticks(t, 7)
	if s := r.state(t); s["state"] != "starting" {
		t.Fatalf("7 s in: %v", s)
	}
	r.ticks(t, 1)
	s := r.state(t)
	if s["state"] != "stopped" || !strings.Contains(s["warning"].(string), "gave no sound in 8 seconds") ||
		strings.Contains(s["warning"].(string), "http") {
		t.Fatalf("8 s in: %v", s)
	}
}

// carAudio is the plugin host's audio client as the module sees it: its turn waits until told.
type carAudio struct {
	mu  sync.Mutex
	ops []string
}

func (a *carAudio) Do(_ context.Context, op, arg string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ops = append(a.ops, strings.TrimSpace(op+" "+arg))
	if op == "focus" {
		return `{"state":"waiting"}`, nil
	}
	return "{}", nil
}

// Through the runtime in the car: the station waits for its turn, starts when granted, is stopped on mpd when paused
// and started again when resumed, and the person's stop gives its turn back. The time from the paused event to mpd's
// stop is measured over 20 pauses (the audio service mutes what has not paused within 1 s).
func TestTheModuleTakesItsTurnInTheCar(t *testing.T) {
	f := &mpd{}
	a := &carAudio{}
	r := load(t, map[string]string{"mpd": f.serve(t)}, a)
	ctx := context.Background()
	if _, err := r.tool(t, "radio_play", `{"station": "Swiss Jazz"}`); err != nil {
		t.Fatal(err)
	}
	if s := r.state(t); s["state"] != "waiting" || s["station"] != "swiss-jazz" {
		t.Fatalf("before its turn: %v", s)
	}
	if err := r.p.AudioEvent(ctx, []byte(`{"event":"granted"}`)); err != nil {
		t.Fatal(err)
	}
	r.ticks(t, 1)
	if s := r.state(t); s["state"] != "playing" {
		t.Fatalf("granted: %v", s)
	}
	var worst, total time.Duration
	for i := 0; i < 20; i++ {
		at := time.Now()
		if err := r.p.AudioEvent(ctx, []byte(`{"event":"paused"}`)); err != nil {
			t.Fatal(err)
		}
		d := time.Since(at)
		f.mu.Lock()
		stopped := f.state == "stop"
		f.mu.Unlock()
		if s := r.state(t); s["state"] != "paused" || !stopped {
			t.Fatalf("paused: %v, mpd stopped %v", s, stopped)
		}
		total += d
		worst = max(worst, d)
		r.p.AudioEvent(ctx, []byte(`{"event":"resumed","resume":true}`))
		r.ticks(t, 1)
		if s := r.state(t); s["state"] != "playing" {
			t.Fatalf("resumed: %v", s)
		}
	}
	t.Logf("paused to mpd stopped: mean %v, worst %v over 20 (on this machine, interpreted as its plugin host runs it)", total/20, worst)
	if worst > time.Second {
		t.Fatalf("a pause took %v, past the audio service's 1 s", worst)
	}
	r.tool(t, "radio_stop", `{}`)
	a.mu.Lock()
	ops := strings.Join(a.ops, "|")
	a.mu.Unlock()
	// The service's pause is told no intent back ("paused" is the person's own: ivx-hmi 4755366).
	if strings.Contains(ops, "intent paused") || !strings.HasPrefix(ops, "focus|intent playing|intent source_changed") && !strings.HasPrefix(ops, "focus|intent playing|intent playing") {
		t.Fatalf("the service was told %s", ops)
	}
	if !strings.HasSuffix(ops, "intent stopped|release") {
		t.Fatalf("the stop told %s", ops)
	}
}

// manifestPages: its manifest's module.limits.memory_pages, the limit its plugin host gives it.
func manifestPages(t *testing.T) uint32 {
	t.Helper()
	b, err := os.ReadFile("../plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`memory_pages: *(\d+)`).FindSubmatch(b)
	if m == nil {
		t.Fatal("plugin.yaml names no module.limits.memory_pages")
	}
	n, _ := strconv.Atoi(string(m[1]))
	return uint32(n)
}

// What memory the module needs, as its plugin host runs it in the car (interpreted): browsing (its tools and its
// view's reads, 200 times each), every station played, then a day of play in ticks with a pause and a resume every
// minute. Its memory only grows (wasm); the Go build's heap takes about 11 hours of this to settle (on 9f1e5a8: 121
// pages from hour 11 to hour 48), TinyGo's stays at 6. So: the second half of the day must take no page more than the
// first, and for the shipped build the manifest's module.limits.memory_pages must leave at least half again of what
// it settled at. Pages are logged per phase.
func TestWhatMemoryItNeeds(t *testing.T) {
	f := &mpd{flowing: true}
	a := &carAudio{}
	r := load(t, map[string]string{"mpd": f.serve(t)}, a)
	ctx := context.Background()
	var phases []string
	note := func(what string) uint32 {
		n := r.p.Pages()
		phases = append(phases, fmt.Sprintf("%s %d", what, n))
		return n
	}
	note("loaded")
	for i := 0; i < 200; i++ {
		r.tool(t, "radio_stations", `{}`)
		r.tool(t, "radio_now", `{}`)
		r.state(t)
	}
	note("browsed")
	list, _ := r.tool(t, "radio_stations", `{}`)
	for _, s := range list["stations"].([]any) {
		id := s.(map[string]any)["id"].(string)
		if _, err := r.tool(t, "radio_play", `{"station": "`+id+`"}`); err != nil {
			t.Fatal(err)
		}
		r.p.AudioEvent(ctx, []byte(`{"event":"granted"}`))
		r.ticks(t, 3)
	}
	note("every station")
	hours := func(n int) {
		for m := 0; m < 60*n; m++ {
			r.ticks(t, 59)
			r.p.AudioEvent(ctx, []byte(`{"event":"paused"}`))
			r.p.AudioEvent(ctx, []byte(`{"event":"resumed","resume":true}`))
			r.ticks(t, 1)
		}
	}
	hours(1)
	note("1 h")
	hours(11)
	settled := note("12 h")
	hours(12)
	day := note("24 h")
	if s := r.state(t); s["state"] != "playing" {
		t.Fatalf("after a day: %v", s)
	}
	t.Logf("pages (64 KiB): %s", strings.Join(phases, ", "))
	if day > settled {
		t.Fatalf("it grew while it only played: %d pages after 12 h, %d after 24 h", settled, day)
	}
	if limit := manifestPages(t); shipped && limit < day*3/2 {
		t.Fatalf("memory_pages %d leaves less than half again of the %d it settled at", limit, day)
	}
}
