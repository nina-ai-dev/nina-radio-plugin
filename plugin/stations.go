package plugin

import "strings"

// Station is one of its list's.
type Station struct {
	ID, Name, URL, Genre string
}

// Stations is the list: fixed, shipped with it (ivx-controller's ruling: no directory look-up from the car in this
// work; a look-up sends the car's languages to an outside service). Public streams of their own stations.
var Stations = []Station{
	{"groove-salad", "SomaFM Groove Salad", "https://ice2.somafm.com/groovesalad-128-mp3", "ambient"},
	{"drone-zone", "SomaFM Drone Zone", "https://ice2.somafm.com/dronezone-128-mp3", "ambient"},
	{"secret-agent", "SomaFM Secret Agent", "https://ice2.somafm.com/secretagent-128-mp3", "lounge"},
	{"radio-paradise", "Radio Paradise", "https://stream.radioparadise.com/mp3-128", "eclectic"},
	{"swiss-jazz", "Radio Swiss Jazz", "https://stream.srg-ssr.ch/m/rsj/mp3_128", "jazz"},
}

func byID(list []Station, id string) (Station, bool) {
	for _, s := range list {
		if s.ID == strings.TrimSpace(id) {
			return s, true
		}
	}
	return Station{}, false
}

// generic are words a station's name carries that do not name it (nina-core music: "Play Radio Swiss Jazz" heard
// as "Swiss Jazz").
var generic = map[string]bool{"radio": true, "the": true, "fm": true, "station": true}

func core(s string) string {
	var kept []string
	for _, w := range strings.Fields(strings.ToLower(s)) {
		w = strings.Trim(w, ".,!?'\"")
		if w != "" && !generic[w] {
			kept = append(kept, w)
		}
	}
	return strings.Join(kept, " ")
}

// byName: the station whose name, less its generic words, is the words less theirs.
func byName(list []Station, words string) (Station, bool) {
	want := core(words)
	if want == "" {
		return Station{}, false
	}
	for _, s := range list {
		if core(s.Name) == want {
			return s, true
		}
	}
	return Station{}, false
}
