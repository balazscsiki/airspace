package main

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Helykeresés a beállításokhoz: város vagy cím → koordináta (OpenStreetMap Nominatim, kulcs nélkül).
// A Nominatim használati szabályai szerint legfeljebb 1 kérés/mp, azonosító User-Agenttel, és nem
// gépelés közbeni (autocomplete) kereséssel: a felület csak gombnyomásra/Enterre keres, a szerver
// pedig ütemez és gyorsítótáraz. A tesztek felülírhatják a címet.
var geocodeURL = "https://nominatim.openstreetmap.org/search"

const (
	geocodeInterval = 1100 * time.Millisecond
	geocodeLimit    = 6
	geocodeCacheTTL = 24 * time.Hour
	geocodeMaxQuery = 200
)

// Place – egy találat a felületnek.
type Place struct {
	Name   string  `json:"name"`   // a találat rövid neve, pl. "Budapest"
	Detail string  `json:"detail"` // a teljes cím többi része, pl. "Közép-Magyarország, Magyarország"
	Lat    float64 `json:"lat"`
	Lon    float64 `json:"lon"`
}

type nominatimRecord struct {
	Lat         string `json:"lat"`
	Lon         string `json:"lon"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
}

type Geocoder struct {
	client *http.Client
	mu     sync.Mutex // egyszerre egy kérés, köztük legalább geocodeInterval
	last   time.Time
	cache  map[string]geocodeEntry
}

type geocodeEntry struct {
	at     time.Time
	places []Place
}

func NewGeocoder(client *http.Client) *Geocoder {
	return &Geocoder{client: client, cache: map[string]geocodeEntry{}}
}

// Search – a lang a találatok nyelve (Accept-Language), pl. "de".
func (g *Geocoder) Search(q, lang string) ([]Place, error) {
	q = strings.Join(strings.Fields(q), " ")
	if len([]rune(q)) > geocodeMaxQuery {
		q = string([]rune(q)[:geocodeMaxQuery])
	}
	key := lang + "|" + strings.ToLower(q)
	g.mu.Lock()
	defer g.mu.Unlock()
	if e, ok := g.cache[key]; ok && time.Since(e.at) < geocodeCacheTTL {
		return e.places, nil
	}
	if wait := geocodeInterval - time.Since(g.last); wait > 0 {
		time.Sleep(wait)
	}
	g.last = time.Now()
	v := url.Values{"q": {q}, "format": {"jsonv2"}, "limit": {strconv.Itoa(geocodeLimit)}}
	if lang != "" {
		v.Set("accept-language", lang)
	}
	var data []nominatimRecord
	if err := getJSON(g.client, geocodeURL+"?"+v.Encode(), &data); err != nil && err != errNoContent {
		return nil, err
	}
	places := []Place{}
	seen := map[string]bool{} // pl. Salzburg a város és a tartomány is: ugyanaz a felirat csak egyszer (a fontosabb)
	for _, r := range data {
		lat, err1 := strconv.ParseFloat(r.Lat, 64)
		lon, err2 := strconv.ParseFloat(r.Lon, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		name, detail := r.Name, r.DisplayName
		if first, rest, ok := strings.Cut(r.DisplayName, ", "); ok {
			if name == "" {
				name = first
			}
			if first == name {
				detail = rest
			}
		}
		if name == "" {
			name, detail = r.DisplayName, ""
		}
		if seen[name+"|"+detail] {
			continue
		}
		seen[name+"|"+detail] = true
		places = append(places, Place{Name: name, Detail: detail, Lat: lat, Lon: lon})
	}
	if len(g.cache) > 200 {
		g.cache = map[string]geocodeEntry{}
	}
	g.cache[key] = geocodeEntry{at: time.Now(), places: places}
	return places, nil
}
