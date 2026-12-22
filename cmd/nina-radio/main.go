//go:build wasip1

// nina-radio: the radio as a WASM module on Nina's contract (nina-live wasmplug/ABI.md), in her process at home or
// in its own plugin host in the car (GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared, or TinyGo's
// -target=wasip1 -buildmode=c-shared). This file is the edge: her facilities (imports, module "nina") as the
// plugin's Host, and its exports over buffers made once. The radio itself is package plugin.
package main

import (
	"errors"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/nina-ai-dev/nina-radio-plugin/plugin"
)

func main() {} // a reactor: Nina calls its exports

var (
	in   [8 << 10]byte  // Nina writes a request here (nina_in)
	out  [16 << 10]byte // an answer
	sbuf [8 << 10]byte  // a socket's event, or a facility's reason
	p    = &plugin.Plugin{H: host{}}
)

func ptr(b []byte) uint32 {
	if cap(b) == 0 {
		return 0
	}
	return uint32(uintptr(unsafe.Pointer(unsafe.SliceData(b[:1]))))
}

func sptr(s string) uint32 {
	if len(s) == 0 {
		return 0
	}
	return uint32(uintptr(unsafe.Pointer(unsafe.StringData(s))))
}

func answer(b []byte) uint64 { return uint64(ptr(out[:]))<<32 | uint64(copy(out[:], b)) }

func fail(reason string) uint64 {
	return 1<<63 | uint64(ptr(out[:]))<<32 | uint64(copy(out[:], reason))
}

//go:wasmexport nina_in
func ninaIn(n uint32) uint32 {
	if int(n) > len(in) {
		return 0
	}
	return ptr(in[:])
}

//go:wasmexport nina_start
func ninaStart() uint64 {
	if err := p.Start(); err != nil {
		return fail(err.Error())
	}
	return answer(nil)
}

//go:wasmexport nina_tick
func ninaTick(now int64) { p.Tick(time.UnixMilli(now)) }

//go:wasmexport nina_tool
func ninaTool(nlen, alen uint32) uint64 {
	s, err := p.Tool(string(in[:nlen]), in[nlen:nlen+alen])
	if err != nil {
		return fail(err.Error())
	}
	if len(s) > len(out) {
		return fail("its answer is larger than its buffer")
	}
	return answer(unsafe.Slice(unsafe.StringData(s), len(s)))
}

//go:wasmexport nina_ui
func ninaUI(n uint32) uint64 {
	req := in[:n]
	line := req
	for i, c := range req {
		if c == '\n' {
			line, req = req[:i], req[i+1:]
			break
		}
	}
	method, path := line, line[:0]
	for i, c := range line {
		if c == ' ' {
			method, path = line[:i], line[i+1:]
			break
		}
	}
	code, body := p.UI(string(method), string(path), req)
	o := strconv.AppendInt(out[:0], int64(code), 10)
	o = append(o, '\n')
	if len(o)+len(body) > len(out) {
		return fail("its answer is larger than its buffer")
	}
	o = append(o, body...)
	return uint64(ptr(out[:]))<<32 | uint64(len(o))
}

// nina_recv: its sockets are pulled (sock_recv), so only the audio service's decisions come here (kind 7, id 0).
//
//go:wasmexport nina_recv
func ninaRecv(id, kind, n uint32) uint64 {
	if kind == 7 && int(n) <= len(in) {
		p.AudioEvent(in[:n])
	}
	return answer(nil)
}

// Nina's facilities (those it uses).

//go:wasmimport nina sock_open
func hostSockOpen(specP, specN, outP, outCap uint32) int32

//go:wasmimport nina sock_send
func hostSockSend(id, p, n uint32) int32

//go:wasmimport nina sock_recv
func hostSockRecv(id, wait, outP, outCap uint32) int64

//go:wasmimport nina sock_close
func hostSockClose(id uint32) int32

//go:wasmimport nina tell
func hostTell(actP, actN, argP, argN, outP, outCap uint32) int32

//go:wasmimport nina log
func hostLog(p, n uint32)

//go:wasmimport nina json
func hostJSON(docP, docN, pathP, pathN, outP, outCap uint32) int32

//go:wasmimport nina clock
func hostClock(outP, outCap uint32) int32

//go:wasmimport nina audio
func hostAudio(opP, opN, argP, argN, outP, outCap uint32) int32

type host struct{}

func (host) SockOpen(spec string) (uint32, error) {
	n := hostSockOpen(sptr(spec), uint32(len(spec)), ptr(sbuf[:]), uint32(len(sbuf)))
	runtime.KeepAlive(spec)
	if n < 0 {
		return 0, errors.New(string(sbuf[:min(int(-n), len(sbuf))]))
	}
	return uint32(n), nil
}

func (host) SockSend(id uint32, line string) error {
	n := hostSockSend(id, sptr(line), uint32(len(line)))
	runtime.KeepAlive(line)
	if n < 0 {
		return errors.New("sock_send " + strconv.Itoa(int(n)))
	}
	return nil
}

func (host) SockRecv(id uint32, wait uint32) (int, string, error) {
	r := hostSockRecv(id, wait, ptr(sbuf[:]), uint32(len(sbuf)))
	if r < 0 {
		return 0, "", errors.New(string(sbuf[:min(int(-r), len(sbuf))]))
	}
	return int(r >> 32), string(sbuf[:uint32(r)]), nil
}

func (host) SockClose(id uint32) { hostSockClose(id) }

func (host) Tell(action string, arg []byte) error {
	n := hostTell(sptr(action), uint32(len(action)), ptr(arg), uint32(len(arg)), ptr(sbuf[:]), uint32(len(sbuf)))
	runtime.KeepAlive(action)
	runtime.KeepAlive(arg)
	if n < 0 {
		return errors.New(string(sbuf[:min(int(-n), len(sbuf))]))
	}
	return nil
}

func (host) JSON(doc []byte, path string, o []byte) (int, error) {
	n := hostJSON(ptr(doc), uint32(len(doc)), sptr(path), uint32(len(path)), ptr(o), uint32(len(o)))
	runtime.KeepAlive(doc)
	runtime.KeepAlive(path)
	if n < 0 {
		return 0, errors.New(string(o[:min(int(-n), len(o))]))
	}
	return int(n), nil
}

func (host) Audio(op, arg string) (string, error) {
	n := hostAudio(sptr(op), uint32(len(op)), sptr(arg), uint32(len(arg)), ptr(sbuf[:]), uint32(len(sbuf)))
	runtime.KeepAlive(op)
	runtime.KeepAlive(arg)
	if n < 0 {
		return "", errors.New(string(sbuf[:min(int(-n), len(sbuf))]))
	}
	return string(sbuf[:n]), nil
}

func (host) Log(line string) { hostLog(sptr(line), uint32(len(line))); runtime.KeepAlive(line) }

// Now is her clock (the clock facility: her time, the one her ticks carry), not the module's own WASI clock.
func (host) Now() time.Time {
	var b [96]byte
	if n := hostClock(ptr(b[:]), uint32(len(b))); n > 0 {
		at, _, _ := strings.Cut(string(b[:n]), " ")
		if t, err := time.Parse(time.RFC3339, at); err == nil {
			return t
		}
	}
	return time.Now()
}
