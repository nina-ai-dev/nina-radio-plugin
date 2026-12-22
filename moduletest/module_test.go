// Package moduletest runs the radio's built module in Nina's own plugin runtime (nina-live wasmplug), with a fake
// mpd on a unix socket placed as the service its plugin.yaml names: the contract end to end (service://mpd,
// Frame: line, Pull: yes), its tools, its routes, its ticks on her clock.
package moduletest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nina-ai-dev/nina-live/wasmplug"
)

var wasm []byte

func TestMain(m *testing.M) {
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

func load(t *testing.T, services map[string]string) *radio {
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
