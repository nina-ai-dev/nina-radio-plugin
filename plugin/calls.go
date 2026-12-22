package plugin

import "errors"

// arg is a string member of a request's JSON, through Nina's json facility ("" when absent).
func (p *Plugin) arg(doc []byte, name string) string {
	if len(doc) == 0 {
		return ""
	}
	var buf [512]byte
	n, err := p.H.JSON(doc, name, buf[:])
	if err != nil {
		return ""
	}
	return string(buf[:n])
}

// Tool is one of its MCP tools (plugin.yaml), for Nina's tasks.
func (p *Plugin) Tool(name string, args []byte) (string, error) {
	var err error
	switch name {
	case "radio_stations":
		return string(p.stationsJSON()), nil
	case "radio_now":
	case "radio_play":
		station := p.arg(args, "station")
		if station == "" {
			return "", errors.New("which station: its id or name from radio_stations")
		}
		err = p.Play(station)
	case "radio_next":
		err = p.Next()
	case "radio_stop":
		err = p.Stop()
	default:
		return "", errors.New("no tool " + name)
	}
	if err != nil {
		return "", errors.New(plainOr(err))
	}
	return string(p.st.JSON()), nil
}

// UI is its routes for her screens and the car's view: GET /ui/state, GET /ui/stations, POST /ui/play {"station"},
// POST /ui/next, POST /ui/stop. Each answer carries the state's revision; a refusal is 4xx with {"error", "state"}.
func (p *Plugin) UI(method, path string, body []byte) (int, []byte) {
	route := method + " " + path
	var err error
	switch route {
	case "GET /ui/state":
		return 200, p.st.JSON()
	case "GET /ui/stations":
		return 200, p.stationsJSON()
	case "POST /ui/play":
		station := p.arg(body, "station")
		if station == "" {
			return 400, p.refusal("which station: its id")
		}
		err = p.Play(station)
	case "POST /ui/next":
		err = p.Next()
	case "POST /ui/stop":
		err = p.Stop()
	default:
		return 404, p.refusal("no route " + route)
	}
	if err != nil {
		return 409, p.refusal(plainOr(err))
	}
	return 200, p.st.JSON()
}

// plainOr: a station's or the player's failure in plain words, any other refusal (an unknown station) as it is.
func plainOr(err error) string {
	var se *StationError
	var pe *PlayerError
	if errors.As(err, &se) || errors.As(err, &pe) {
		return plain(err)
	}
	return err.Error()
}

func (p *Plugin) refusal(why string) []byte {
	return newObj().str("error", why).raw("state", p.st.JSON()).done()
}

// stationsJSON: the list (id, name, genre; never its address), which are set aside, and the revision.
func (p *Plugin) stationsJSON() []byte {
	list := []byte{'['}
	for i, s := range p.stations {
		if i > 0 {
			list = append(list, ',')
		}
		o := newObj().str("id", s.ID).str("name", s.Name).opt("genre", s.Genre)
		if p.aside[s.ID] {
			o.yes("aside")
		}
		list = append(list, o.done()...)
	}
	list = append(list, ']')
	return newObj().num("revision", p.st.Revision).str("start", p.st.Start).raw("stations", list).done()
}
