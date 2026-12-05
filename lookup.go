package main

// Gép- és útvonaladatok (adsbdb.com) lemezes cache-sel, plusz fotó-proxy.
//
// Az útvonal (honnan–hová) a hívójel alapján egy közösségi adatbázisból jön, nem a géptől:
// menetrendszerű járatoknál általában jó, de lehet elavult vagy hiányzó.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var adsbdbBase = "https://api.adsbdb.com/v0" // a tesztek felülírhatják

var (
	hexRe      = regexp.MustCompile(`^[0-9a-f]{6}$`)
	callsignRe = regexp.MustCompile(`^[A-Z0-9]{2,8}$`)
	errBadHex  = errors.New("hibás hex azonosító")
)

const (
	aircraftTTL    = 7 * 24 * time.Hour // a gép adatai ritkán változnak
	routeTTL       = 12 * time.Hour
	missTTL        = 6 * time.Hour // "nincs adat" válasz cache-ideje
	maxPhotoBytes  = 3 << 20
	maxLookupBytes = 2 << 20
)

type Airport struct {
	ICAO    string `json:"icao"`
	IATA    string `json:"iata"`
	Name    string `json:"name"`
	City    string `json:"city"`
	Country string `json:"country"`
	CC      string `json:"country_iso,omitempty"` // ISO 3166-1 alpha-2, pl. "DE"
	// A felület ebből ellenőrzi az irányt: a hívójelhez rendelt útvonal sokszor csak az egyik irányé
	// (pl. a DLH11A oda-vissza ugyanaz), ilyenkor fordítva jelenítjük meg.
	Lat *float64 `json:"lat,omitempty"`
	Lon *float64 `json:"lon,omitempty"`
}

type Route struct {
	Airline     string   `json:"airline"`
	Origin      *Airport `json:"origin"`
	Midpoint    *Airport `json:"midpoint"`
	Destination *Airport `json:"destination"`
}

// aircraftInfo – a cache-ben tárolt forma (a fotó eredeti URL-jével).
type aircraftInfo struct {
	Type         string `json:"type"`
	ICAOType     string `json:"icao_type"`
	Manufacturer string `json:"manufacturer"`
	Registration string `json:"registration"`
	Owner        string `json:"owner"`
	Country      string `json:"country"`
	PhotoSource  string `json:"photo_source"`
}

// AircraftDetails – amit a felület kap (a fotó a helyi proxyn keresztül).
type AircraftDetails struct {
	Type         string  `json:"type"`
	ICAOType     string  `json:"icao_type"`
	Manufacturer string  `json:"manufacturer"`
	Registration string  `json:"registration"`
	Owner        string  `json:"owner"`
	Country      string  `json:"country"`
	Photo        *string `json:"photo"`
}

type LookupResult struct {
	Hex      string           `json:"hex"`
	Callsign string           `json:"callsign"`
	Aircraft *AircraftDetails `json:"aircraft"`
	Route    *Route           `json:"route"`
}

// --- az adsbdb válaszának szerkezete
type dbAirport struct {
	ICAO         string   `json:"icao_code"`
	IATA         string   `json:"iata_code"`
	Name         string   `json:"name"`
	Municipality string   `json:"municipality"`
	Country      string   `json:"country_name"`
	CountryISO   string   `json:"country_iso_name"`
	Latitude     *float64 `json:"latitude"`
	Longitude    *float64 `json:"longitude"`
}

type dbRoute struct {
	Airline *struct {
		Name string `json:"name"`
	} `json:"airline"`
	Origin      *dbAirport `json:"origin"`
	Midpoint    *dbAirport `json:"midpoint"`
	Destination *dbAirport `json:"destination"`
}

type dbAircraft struct {
	Type            string `json:"type"`
	ICAOType        string `json:"icao_type"`
	Manufacturer    string `json:"manufacturer"`
	Registration    string `json:"registration"`
	RegisteredOwner string `json:"registered_owner"`
	Country         string `json:"registered_owner_country_name"`
	URLPhoto        string `json:"url_photo"`
	URLPhotoThumb   string `json:"url_photo_thumbnail"`
}

type dbBody struct {
	Aircraft    *dbAircraft `json:"aircraft"`
	FlightRoute *dbRoute    `json:"flightroute"`
}

// parseDB – a "response" mező objektum (találat) vagy szöveg (pl. "unknown aircraft").
func parseDB(body []byte) dbBody {
	var wrap struct {
		Response json.RawMessage `json:"response"`
	}
	var out dbBody
	if json.Unmarshal(body, &wrap) == nil && len(wrap.Response) > 0 && wrap.Response[0] == '{' {
		json.Unmarshal(wrap.Response, &out)
	}
	return out
}

func toAirport(a *dbAirport) *Airport {
	if a == nil || (a.ICAO == "" && a.IATA == "" && a.Name == "") {
		return nil
	}
	return &Airport{ICAO: a.ICAO, IATA: a.IATA, Name: a.Name, City: a.Municipality, Country: a.Country,
		CC: a.CountryISO, Lat: a.Latitude, Lon: a.Longitude}
}

func toRoute(r *dbRoute) *Route {
	if r == nil {
		return nil
	}
	out := &Route{Origin: toAirport(r.Origin), Midpoint: toAirport(r.Midpoint), Destination: toAirport(r.Destination)}
	if out.Origin == nil && out.Destination == nil {
		return nil
	}
	if r.Airline != nil {
		out.Airline = r.Airline.Name
	}
	return out
}

func toAircraftInfo(a *dbAircraft) *aircraftInfo {
	if a == nil {
		return nil
	}
	photo := a.URLPhoto
	if photo == "" {
		photo = a.URLPhotoThumb
	}
	return &aircraftInfo{Type: a.Type, ICAOType: a.ICAOType, Manufacturer: a.Manufacturer,
		Registration: a.Registration, Owner: a.RegisteredOwner, Country: a.Country, PhotoSource: photo}
}

type cacheEntry struct {
	Fetched float64         `json:"fetched"`
	Value   json.RawMessage `json:"value"`
}

func (e cacheEntry) miss() bool { return len(e.Value) == 0 || string(e.Value) == "null" }

type Lookup struct {
	cfg    *Config
	client *http.Client
	mu     sync.Mutex // egyszerre egy külső lekérés: kíméli a szolgáltatót és a tabletet
}

// routeKind – az útvonal-cache mappája. A repterek koordinátái óta új név: a régi ("route") bejegyzésekből
// hiányoznak, ezért azokat induláskor töröljük, és újra lekérjük.
const routeKind = "routes"

func NewLookup(cfg *Config, client *http.Client) *Lookup {
	os.RemoveAll(filepath.Join(cfg.CacheDir, "route"))
	return &Lookup{cfg: cfg, client: client}
}

func (l *Lookup) cachePath(kind, key string) string {
	return filepath.Join(l.cfg.CacheDir, kind, key+".json")
}

func (l *Lookup) cached(kind, key string) (cacheEntry, bool) {
	var e cacheEntry
	if !readJSONFile(l.cachePath(kind, key), &e) {
		return e, false
	}
	ttl := missTTL
	if !e.miss() {
		ttl = routeTTL
		if kind == "aircraft" {
			ttl = aircraftTTL
		}
	}
	age := time.Duration((nowSeconds() - e.Fetched) * float64(time.Second))
	return e, age < ttl
}

func (l *Lookup) store(kind, key string, value any) cacheEntry {
	raw, _ := json.Marshal(value) // nil pointer → null ("nincs adat")
	e := cacheEntry{Fetched: nowSeconds(), Value: raw}
	if b, err := json.Marshal(e); err == nil {
		if err := atomicWrite(l.cachePath(kind, key), b); err != nil {
			log.Printf("cache írása sikertelen: %v", err)
		}
	}
	return e
}

func (l *Lookup) fetch(u string) (int, []byte, error) {
	resp, err := l.client.Get(u)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxLookupBytes))
	return resp.StatusCode, body, err
}

func (l *Lookup) Get(hex, callsign string) (*LookupResult, error) {
	hex = strings.ToLower(hex)
	if !hexRe.MatchString(hex) {
		return nil, errBadHex
	}
	callsign = strings.ToUpper(strings.TrimSpace(callsign))
	if !callsignRe.MatchString(callsign) {
		callsign = ""
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	ac, acOK := l.cached("aircraft", hex)
	rt, rtOK := cacheEntry{}, true
	if callsign != "" {
		rt, rtOK = l.cached(routeKind, callsign)
	}

	if !acOK || !rtOK {
		u := adsbdbBase + "/aircraft/" + strings.ToUpper(hex)
		if callsign != "" {
			u += "?callsign=" + url.QueryEscape(callsign)
		}
		status, body, err := l.fetch(u)
		if err != nil {
			return nil, err
		}
		switch status {
		case http.StatusOK:
			b := parseDB(body)
			ac = l.store("aircraft", hex, toAircraftInfo(b.Aircraft))
			if callsign != "" {
				rt = l.store(routeKind, callsign, toRoute(b.FlightRoute))
			}
		case http.StatusNotFound:
			ac = l.store("aircraft", hex, nil)
			if !rtOK { // a gép ismeretlen, de a hívójel alapján még lehet útvonal
				st2, b2, err := l.fetch(adsbdbBase + "/callsign/" + url.PathEscape(callsign))
				if err != nil {
					return nil, err
				}
				switch st2 {
				case http.StatusOK:
					rt = l.store(routeKind, callsign, toRoute(parseDB(b2).FlightRoute))
				case http.StatusNotFound:
					rt = l.store(routeKind, callsign, nil)
				default:
					return nil, &httpStatusError{Code: st2, URL: "adsbdb callsign"}
				}
			}
		default:
			return nil, &httpStatusError{Code: status, URL: "adsbdb aircraft"}
		}
	}

	res := &LookupResult{Hex: hex, Callsign: callsign}
	if !rt.miss() {
		var r Route
		if json.Unmarshal(rt.Value, &r) == nil {
			res.Route = &r
		}
	}
	if !ac.miss() {
		var info aircraftInfo
		if json.Unmarshal(ac.Value, &info) == nil {
			res.Aircraft = &AircraftDetails{Type: info.Type, ICAOType: info.ICAOType, Manufacturer: info.Manufacturer,
				Registration: info.Registration, Owner: info.Owner, Country: info.Country}
			if info.PhotoSource != "" {
				p := fmt.Sprintf("/api/photo/%s.jpg", hex)
				res.Aircraft.Photo = &p
			}
		}
	}
	return res, nil
}

// Photo – a gép fotójának helyi útvonala; első kéréskor letölti és elmenti.
func (l *Lookup) Photo(hex string) (string, bool) {
	hex = strings.ToLower(hex)
	if !hexRe.MatchString(hex) {
		return "", false
	}
	path := filepath.Join(l.cfg.CacheDir, "photos", hex+".jpg")
	if fileExists(path) {
		return path, true
	}
	var e cacheEntry
	if !readJSONFile(l.cachePath("aircraft", hex), &e) || e.miss() {
		return "", false
	}
	var info aircraftInfo
	if json.Unmarshal(e.Value, &info) != nil ||
		!(strings.HasPrefix(info.PhotoSource, "https://") || strings.HasPrefix(info.PhotoSource, "http://")) {
		return "", false
	}
	resp, err := l.client.Get(info.PhotoSource)
	if err != nil {
		log.Printf("fotó letöltése sikertelen (%s): %v", info.PhotoSource, err)
		return "", false
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPhotoBytes+1))
	if err != nil || resp.StatusCode != http.StatusOK || len(data) == 0 || len(data) > maxPhotoBytes {
		return "", false
	}
	if err := atomicWrite(path, data); err != nil {
		log.Printf("fotó mentése sikertelen: %v", err)
		return "", false
	}
	return path, true
}
