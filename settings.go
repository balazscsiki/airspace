package main

// A felületről módosítható beállítások (középpont, sugár, METAR, váltási idő).
//
// Induláskor a .env / környezet értékei az alapok; a felületen mentett értékek egy JSON fájlba kerülnek
// (FT_SETTINGS_FILE), és felülírják azokat. A "Visszaállítás" törli a fájlt, ekkor újra a .env értékei élnek.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"
	"sync"
)

// LiveValues – a futás közben módosítható értékek.
type LiveValues struct {
	HasCenter     bool    `json:"has_center"`
	CenterLat     float64 `json:"center_lat"`
	CenterLon     float64 `json:"center_lon"`
	RadiusKM      float64 `json:"radius_km"`
	MetarStation  string  `json:"metar_station"`
	RotateSeconds float64 `json:"rotate_seconds"`
	RadarEnabled  bool    `json:"radar_enabled"`
	CloudsEnabled bool    `json:"clouds_enabled"` // felhőréteg (EUMETSAT infravörös műholdkép)
}

func (v LiveValues) RadiusNM() float64 { return v.RadiusKM / 1.852 }

var metarRe = regexp.MustCompile(`^[A-Z0-9]{3,4}$`)

// ValidationError – a hibás mezők listájával: a felület ezek alapján a saját nyelvén írja ki a hibát.
type ValidationError struct {
	Fields []string // a JSON mezőnevek, pl. "center_lat"
	msgs   []string
}

func (e *ValidationError) Error() string { return strings.Join(e.msgs, "; ") }

// Validate – az értékek ellenőrzése és normalizálása (mentés előtt).
func (v *LiveValues) Validate() error {
	var errs, fields []string
	bad := func(field, msg string) { fields, errs = append(fields, field), append(errs, msg) }
	v.MetarStation = strings.ToUpper(strings.TrimSpace(v.MetarStation))
	if v.HasCenter {
		if v.CenterLat < -85 || v.CenterLat > 85 {
			bad("center_lat", "a szélesség -85 és 85 között legyen")
		}
		if v.CenterLon < -180 || v.CenterLon > 180 {
			bad("center_lon", "a hosszúság -180 és 180 között legyen")
		}
	}
	if v.RadiusKM < 1 || v.RadiusKM > 463 {
		bad("radius_km", "a sugár 1 és 463 km között legyen")
	}
	if v.MetarStation != "" && !metarRe.MatchString(v.MetarStation) {
		bad("metar_station", "a METAR állomás 3–4 betűs ICAO kód legyen (pl. LHBP), AUTO vagy üres")
	}
	if v.RotateSeconds < 3 || v.RotateSeconds > 600 {
		bad("rotate_seconds", "a váltási idő 3 és 600 mp között legyen")
	}
	if len(errs) > 0 {
		return &ValidationError{Fields: fields, msgs: errs}
	}
	return nil
}

// Live – a módosítható beállítások aktuális állapota; a pollerek minden körben innen olvasnak.
type Live struct {
	mu       sync.RWMutex
	v        LiveValues
	defaults LiveValues // a .env / környezet értékei
	rev      int64      // minden változáskor nő: a felület ebből tudja, hogy újra kell töltenie
	path     string
	subs     []chan struct{}
}

// NewLive – a .env értékeiből indul, és ha van mentett beállításfájl, azt rátölti.
func NewLive(defaults LiveValues, path string) *Live {
	l := &Live{v: defaults, defaults: defaults, rev: 1, path: path}
	if path == "" {
		return l
	}
	var saved LiveValues
	if readJSONFile(path, &saved) {
		if err := saved.Validate(); err != nil {
			log.Printf("a mentett beállítások hibásak, a .env értékei érvényesek (%s): %v", path, err)
		} else {
			l.v = saved
			log.Printf("mentett beállítások betöltve: %s", path)
		}
	}
	return l
}

func (l *Live) Get() LiveValues {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.v
}

func (l *Live) Rev() int64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.rev
}

// Customized – van-e a felületről mentett, a .env-től eltérő beállítás.
func (l *Live) Customized() bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.v != l.defaults
}

// Subscribe – csatorna, amely jelez, ha a beállítások változtak (a pollerek azonnal újrakérnek).
func (l *Live) Subscribe() <-chan struct{} {
	ch := make(chan struct{}, 1)
	l.mu.Lock()
	l.subs = append(l.subs, ch)
	l.mu.Unlock()
	return ch
}

func (l *Live) apply(v LiveValues) {
	l.mu.Lock()
	l.v = v
	l.rev++
	subs := l.subs
	l.mu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Set – új értékek ellenőrzése, mentése és élesítése.
func (l *Live) Set(v LiveValues) error {
	if err := v.Validate(); err != nil {
		return err
	}
	if l.path != "" {
		b, _ := json.MarshalIndent(v, "", "  ")
		if err := atomicWrite(l.path, append(b, '\n')); err != nil {
			return fmt.Errorf("a beállítások mentése sikertelen: %w", err)
		}
	}
	l.apply(v)
	return nil
}

// Reset – a mentett beállítások törlése: újra a .env értékei érvényesek.
func (l *Live) Reset() error {
	if l.path != "" {
		if err := os.Remove(l.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("a beállításfájl törlése sikertelen: %w", err)
		}
	}
	l.apply(l.defaults)
	return nil
}
