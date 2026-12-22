# nina-radio-plugin

The internet radio for Nina, at home and in the car: a fixed list of stations, one played at a time on a Music Player
Daemon the device provides. One WASM module on Nina's plugin contract (nina-live `wasmplug/ABI.md`). At home it runs
in her process; in the car (IVX) it runs in a plugin host of its own, its tools reached by Nina over MCP and its
routes by the car's view (IVX HMI architecture §19; subjects s-5a657c06 and s-231e13df).

Status: **step 2 of s-5a657c06, the module on a host target with tests.** The manifest is a draft. It isn't in the
marketplace, and it hasn't run in a real Nina yet.

```sh
go test ./plugin                                       # the radio's behaviour against a fake mpd
cd moduletest && go test ./...                         # the built module in Nina's runtime, a fake mpd on its service
GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o nina-radio.wasm ./cmd/nina-radio
```

## What it does

| | |
|---|---|
| Tools (her tasks) | `radio_stations`, `radio_now` (reads); `radio_play {station}`, `radio_next`, `radio_stop` |
| Routes (her screens, the car's view) | `GET /ui/state`, `GET /ui/stations`, `POST /ui/play {"station"}`, `POST /ui/next`, `POST /ui/stop` |
| State | `{revision, start, state: stopped\|starting\|playing, station, name, asked, warning}` in every answer, and told as her event `radio_state` on each change. A view that comes back reads `/ui/state` |
| Its player | `service://mpd`, `Frame: line`: the device places mpd (her setting at home, the image's table in the car); the module never learns an address |

**Its behaviour**, from nina-core `music/` (NOTICE):
- A station is heard only when mpd decodes it, within 8 s of its start.
- **The person's own pick that gives no sound is warned and set aside. It isn't swapped for another.**
- "Next" gives way silently past a station that won't play, and never brings back the one it left.
- A station playing is checked every 4 s. Two readings in a row without sound mean it went quiet.
- A player that isn't there sets no station aside, and the warning names the player.
- What it says carries no address, code or decoder message.

**Not here:**
- her taste and the time of day;
- Home Assistant;
- the player's volume, and pausing for her voice. In the car the audio service ducks and pauses (the audio-focus
  facility comes in a later step); at home, Nina does.

**Its stations** are a fixed list in `plugin/stations.go`. The car looks nothing up in a directory: a look-up would
send the car's languages to an outside service.

The module carries no frameworks (ABI.md). It reads its requests through Nina's `json` facility, and writes its
answers itself (`plugin/jsonw.go`).
