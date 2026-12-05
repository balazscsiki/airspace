package main

import (
	"context"
	"log"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Aircraft – normalizált gépadat. Az egységek repülősek (ft, kt, ft/min, NM), a felület számolja át metrikusra.
type Aircraft struct {
	Hex      string   `json:"hex"`
	Callsign string   `json:"callsign"`
	Reg      string   `json:"reg"`
	Type     string   `json:"type"`
	Lat      float64  `json:"lat"`
	Lon      float64  `json:"lon"`
	Alt      *int     `json:"alt"`
	Ground   bool     `json:"ground"`
	GS       *float64 `json:"gs"`
	Track    *float64 `json:"track"`
	VRate    *float64 `json:"vrate"`
	Squawk   string   `json:"squawk"`
	Category string   `json:"category"`
	SeenPos  float64  `json:"seen_pos"`
	DistNM   float64  `json:"dist_nm"`
	Trail    [][3]any `json:"trail"`
}

func numField(m map[string]any, keys ...string) *float64 {
	for _, k := range keys {
		if v, ok := m[k].(float64); ok {
			return &v
		}
	}
	return nil
}

func strField(m map[string]any, key string) string {
	switch v := m[key].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

// normalizeAircraft – adsb.fi / adsb.lol / readsb formátumból egységes rekord; nil, ha nincs pozíció.
func normalizeAircraft(m map[string]any, centerLat, centerLon float64) *Aircraft {
	lat, lon := numField(m, "lat"), numField(m, "lon")
	if lat == nil || lon == nil {
		if last, ok := m["lastPosition"].(map[string]any); ok {
			lat, lon = numField(last, "lat"), numField(last, "lon")
		}
	}
	if lat == nil || lon == nil {
		return nil
	}
	hex := strings.TrimLeft(strings.ToLower(strField(m, "hex")), "~")
	if hex == "" {
		return nil
	}

	a := &Aircraft{
		Hex:      hex,
		Callsign: strings.TrimSpace(strField(m, "flight")),
		Reg:      strField(m, "r"),
		Type:     strField(m, "t"),
		Lat:      round(*lat, 5),
		Lon:      round(*lon, 5),
		Ground:   m["alt_baro"] == "ground",
		GS:       numField(m, "gs"),
		Track:    numField(m, "track", "true_heading", "mag_heading"),
		VRate:    numField(m, "baro_rate", "geom_rate"),
		Squawk:   strField(m, "squawk"),
		Category: strField(m, "category"),
		DistNM:   round(distanceNM(centerLat, centerLon, *lat, *lon), 1),
	}
	if a.Ground {
		zero := 0
		a.Alt = &zero
	} else if alt := numField(m, "alt_baro", "alt_geom"); alt != nil {
		v := int(math.Round(*alt))
		a.Alt = &v
	}
	if seen := numField(m, "seen_pos", "seen"); seen != nil {
		a.SeenPos = *seen
	}
	return a
}

func fetchAircraft(cfg *Config, v LiveValues, p *AircraftPoller) ([]*Aircraft, error) {
	u := strings.NewReplacer(
		"{lat}", strconv.FormatFloat(v.CenterLat, 'f', -1, 64),
		"{lon}", strconv.FormatFloat(v.CenterLon, 'f', -1, 64),
		"{dist}", strconv.Itoa(max(1, int(math.Round(v.RadiusNM())))),
	).Replace(cfg.ADSBURL)

	var data map[string]any
	if err := getJSON(p.client, u, &data); err != nil {
		return nil, err
	}
	raw, _ := data["ac"].([]any)
	if len(raw) == 0 {
		raw, _ = data["aircraft"].([]any) // readsb / tar1090 aircraft.json
	}
	out := make([]*Aircraft, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		// A readsb mindent visszaad, amit lát, ezért itt is szűrünk a sugárra.
		if a := normalizeAircraft(m, v.CenterLat, v.CenterLon); a != nil && a.DistNM <= v.RadiusNM()*1.05 {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DistNM < out[j].DistNM })
	return out, nil
}

// TrailTracker – gépenként az utolsó N pozíció, a memóriában.
type TrailTracker struct {
	maxPoints  int
	staleAfter time.Duration
	trails     map[string][][3]any
	lastSeen   map[string]time.Time
}

func NewTrailTracker(maxPoints int, staleAfter time.Duration) *TrailTracker {
	return &TrailTracker{maxPoints: maxPoints, staleAfter: staleAfter,
		trails: map[string][][3]any{}, lastSeen: map[string]time.Time{}}
}

func (t *TrailTracker) Update(list []*Aircraft, now time.Time) {
	for _, a := range list {
		trail := t.trails[a.Hex]
		var alt any
		if a.Alt != nil {
			alt = *a.Alt
		}
		if n := len(trail); n == 0 || trail[n-1][0] != a.Lat || trail[n-1][1] != a.Lon {
			trail = append(trail, [3]any{a.Lat, a.Lon, alt})
			if len(trail) > t.maxPoints {
				trail = trail[len(trail)-t.maxPoints:]
			}
			t.trails[a.Hex] = trail
		}
		t.lastSeen[a.Hex] = now
		a.Trail = append([][3]any(nil), trail...) // másolat: a kiadott adatot később nem módosítjuk
	}
	for hex, seen := range t.lastSeen {
		if now.Sub(seen) > t.staleAfter {
			delete(t.trails, hex)
			delete(t.lastSeen, hex)
		}
	}
}

type AircraftSnapshot struct {
	Updated    *float64    `json:"updated"`
	OK         bool        `json:"ok"`
	Error      *string     `json:"error"`
	ErrorCode  string      `json:"error_code,omitempty"` // a felület ebből a saját nyelvén írja ki a hibát
	Aircraft   []*Aircraft `json:"aircraft"`
	ServerTime float64     `json:"server_time"`
	// A beállítások verziója: ha eltér attól, amivel a felület betöltődött, a felület újratölt.
	SettingsRev int64 `json:"settings_rev"`
}

// AircraftPoller – háttérben lekéri a gépeket, a legutóbbi állapotot a memóriában tartja.
type AircraftPoller struct {
	cfg    *Config
	client *http.Client
	trails *TrailTracker
	mu     sync.RWMutex
	snap   AircraftSnapshot
}

func NewAircraftPoller(cfg *Config, client *http.Client) *AircraftPoller {
	msg := "Még nincs adat"
	return &AircraftPoller{
		cfg:    cfg,
		client: client,
		trails: NewTrailTracker(cfg.TrailPoints, cfg.StaleAfter),
		snap:   AircraftSnapshot{Error: &msg, ErrorCode: "no_data", Aircraft: []*Aircraft{}},
	}
}

// Snapshot – a legutóbbi állapot másolata; a gépek listáját senki nem módosítja kiadás után.
func (p *AircraftPoller) Snapshot() AircraftSnapshot {
	p.mu.RLock()
	s := p.snap
	p.mu.RUnlock()
	s.ServerTime = nowSeconds()
	s.SettingsRev = p.cfg.Live.Rev()
	return s
}

// reset – új helyszín vagy sugár: a régi gépek és nyomvonalak eldobása.
func (p *AircraftPoller) reset(code, msg string) {
	p.trails = NewTrailTracker(p.cfg.TrailPoints, p.cfg.StaleAfter)
	p.mu.Lock()
	p.snap = AircraftSnapshot{Error: &msg, ErrorCode: code, Aircraft: []*Aircraft{}}
	p.mu.Unlock()
}

func (p *AircraftPoller) Run(ctx context.Context) {
	changed := p.cfg.Live.Subscribe()
	interval := p.cfg.AircraftPoll
	delay := interval
	last := p.cfg.Live.Get()
	for {
		v, rev := p.cfg.Live.Get(), p.cfg.Live.Rev()
		if v.CenterLat != last.CenterLat || v.CenterLon != last.CenterLon || v.RadiusKM != last.RadiusKM || v.HasCenter != last.HasCenter {
			p.reset("location_changed", "Új helyszín – adatok betöltése…")
			delay = interval
		}
		last = v
		if !v.HasCenter {
			p.reset("no_center", "Nincs beállítva a figyelt terület közepe – állítsd be a ⚙ menüben")
			select { // várakozás, amíg a felületen be nem állítják
			case <-ctx.Done():
				return
			case <-changed:
			}
			continue
		}

		started := time.Now()
		list, err := fetchAircraft(p.cfg, v, p)
		if p.cfg.Live.Rev() != rev {
			continue // lekérés közben változott a beállítás: az eredmény már a régi helyre vonatkozik
		}
		if err == nil {
			p.trails.Update(list, started)
			updated := float64(started.UnixNano()) / 1e9
			p.mu.Lock()
			p.snap = AircraftSnapshot{Updated: &updated, OK: true, Aircraft: list}
			p.mu.Unlock()
			delay = interval
		} else {
			log.Printf("ADS-B lekérés sikertelen: %v", err)
			msg := shortError(err)
			p.mu.Lock()
			p.snap.OK = false // az előző gépek és időbélyeg megmarad
			p.snap.Error = &msg
			p.snap.ErrorCode = errorCode(err)
			p.mu.Unlock()
			delay = min(delay*2, time.Minute) // rate limit / hálózati hiba: visszavesz
		}
		wait := max(time.Second, delay-time.Since(started))
		select {
		case <-ctx.Done():
			return
		case <-changed: // új beállítás: azonnal újrakérjük
		case <-time.After(wait):
		}
	}
}
