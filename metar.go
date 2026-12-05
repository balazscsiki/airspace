package main

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// metarAuto – a beállításban: a figyelt terület közepéhez legközelebbi, éppen jelentő állomás.
const metarAuto = "AUTO"

// Metar – egy állomás legutóbbi jelentése: a nyers kód és a felület számára kibontott értékek.
type Metar struct {
	Station        string        `json:"station"`
	Name           string        `json:"name,omitempty"`
	Raw            string        `json:"raw"`
	FlightCategory string        `json:"flight_category"`
	ObsTime        any           `json:"obs_time"`
	Auto           bool          `json:"auto,omitempty"`    // automatikusan választott (legközelebbi) állomás
	DistKM         *float64      `json:"dist_km,omitempty"` // a figyelt terület közepétől
	Decoded        *MetarDecoded `json:"decoded,omitempty"`
}

// MetarDecoded – a jelentés értékei (az aviationweather.gov már kibontja; a látástávolság a nyers kódból jön,
// mert az európai jelentések méterben adják, az API viszont mérföldre váltja).
type MetarDecoded struct {
	WindDir   *int         `json:"wind_dir"`      // fok; nil = változó irány vagy szélcsend
	WindVar   bool         `json:"wind_variable"` // változó irány (VRB)
	WindKT    *float64     `json:"wind_kt"`
	GustKT    *float64     `json:"gust_kt"`
	VisM      *int         `json:"vis_m"` // méter; 10000 = 10 km vagy több
	Cavok     bool         `json:"cavok"` // látás 10 km+, nincs felhő 1500 m alatt, nincs jelentős időjárás
	Wx        string       `json:"wx"`    // időjárási jelenségek kódja, pl. "-RA BR"
	Clouds    []MetarCloud `json:"clouds"`
	Cover     string       `json:"cover"`       // összesített borultság (CLR, NCD, NSC, SKC, FEW…OVC)
	VertVisFt *int         `json:"vert_vis_ft"` // függőleges látás (VV), ha az ég nem látszik
	TempC     *float64     `json:"temp_c"`
	DewC      *float64     `json:"dew_c"`
	QNH       *float64     `json:"qnh_hpa"`
}

type MetarCloud struct {
	Cover  string `json:"cover"`   // FEW, SCT, BKN, OVC
	BaseFt *int   `json:"base_ft"` // a felhőalap a talaj fölött, láb
}

// metarRecord – az aviationweather.gov /api/data/metar JSON válaszának egy eleme.
type metarRecord struct {
	IcaoID   string   `json:"icaoId"`
	RawOb    string   `json:"rawOb"`
	FltCat   string   `json:"fltCat"`
	ObsTime  any      `json:"obsTime"`
	Name     string   `json:"name"`
	Lat      float64  `json:"lat"`
	Lon      float64  `json:"lon"`
	Temp     *float64 `json:"temp"`
	Dewp     *float64 `json:"dewp"`
	Wdir     any      `json:"wdir"` // szám vagy "VRB"
	Wspd     *float64 `json:"wspd"`
	Wgst     *float64 `json:"wgst"`
	Visib    any      `json:"visib"` // mérföld: szám vagy "6+"
	Altim    *float64 `json:"altim"`
	WxString string   `json:"wxString"`
	Cover    string   `json:"cover"`
	Clouds   []struct {
		Cover string `json:"cover"`
		Base  *int   `json:"base"`
	} `json:"clouds"`
}

var (
	metarVisRe = regexp.MustCompile(`^(\d{4})(NDV)?$`)
	metarVVRe  = regexp.MustCompile(`^VV(\d{3})$`)
)

// shortStationName – "Budapest Arpt, BU, HU" → "Budapest".
func shortStationName(name string) string {
	name, _, _ = strings.Cut(name, ",")
	name = strings.TrimSpace(name)
	for _, suffix := range []string{" Intl Arpt", " Intl", " Arpt", " Airport", " Airfield", " Ab"} {
		name = strings.TrimSuffix(name, suffix)
	}
	return name
}

func (r metarRecord) toMetar() *Metar {
	m := &Metar{Station: r.IcaoID, Name: shortStationName(r.Name), Raw: r.RawOb, FlightCategory: r.FltCat, ObsTime: r.ObsTime}
	d := &MetarDecoded{TempC: r.Temp, DewC: r.Dewp, WindKT: r.Wspd, GustKT: r.Wgst, QNH: r.Altim,
		Wx: strings.TrimSpace(r.WxString), Cover: r.Cover, Clouds: []MetarCloud{}}
	switch v := r.Wdir.(type) {
	case float64:
		if r.Wspd == nil || *r.Wspd > 0 {
			dir := int(v)
			d.WindDir = &dir
		}
	case string:
		d.WindVar = strings.EqualFold(v, "VRB")
	}
	for _, c := range r.Clouds {
		if c.Cover != "" {
			d.Clouds = append(d.Clouds, MetarCloud{Cover: c.Cover, BaseFt: c.Base})
		}
	}
	// Látás és függőleges látás a nyers kódból (az első önálló négyjegyű szám a látástávolság méterben).
	for _, tok := range strings.Fields(r.RawOb) {
		switch {
		case tok == "CAVOK":
			d.Cavok = true
			v := 10000
			d.VisM = &v
		case d.VisM == nil && metarVisRe.MatchString(tok):
			v, _ := strconv.Atoi(tok[:4])
			if v == 9999 {
				v = 10000
			}
			d.VisM = &v
		case metarVVRe.MatchString(tok):
			v, _ := strconv.Atoi(tok[2:])
			ft := v * 100
			d.VertVisFt = &ft
		}
	}
	if d.VisM == nil { // pl. amerikai jelentés: mérföldben
		var sm float64
		switch v := r.Visib.(type) {
		case float64:
			sm = v
		case string:
			if strings.HasSuffix(v, "+") {
				sm = 10
			} else {
				sm, _ = strconv.ParseFloat(v, 64)
			}
		}
		if sm > 0 {
			m := int(math.Min(sm*1609.34, 10000))
			d.VisM = &m
		}
	}
	m.Decoded = d
	return m
}

func fetchMetar(client *http.Client, station string) (*Metar, error) {
	if station == "" {
		return nil, nil
	}
	var data []metarRecord
	err := getJSON(client, metarURL+"?"+url.Values{"ids": {station}, "format": {"json"}}.Encode(), &data)
	if errors.Is(err, errNoContent) || (err == nil && len(data) == 0) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if data[0].IcaoID == "" {
		data[0].IcaoID = station
	}
	return data[0].toMetar(), nil
}

// MetarStation – egy közeli, éppen jelentő állomás a beállítások választólistájához.
type MetarStation struct {
	ICAO   string  `json:"icao"`
	Name   string  `json:"name"`
	DistKM float64 `json:"dist_km"`
}

type nearbyMetar struct {
	rec    metarRecord
	distKM float64
}

// fetchNearbyMetars – a pont körüli legutóbbi jelentések távolság szerint. Csak a valóban jelentő állomások
// szerepelnek (a METAR lekérdezés területre szűrve), így nem kínálunk néma állomást.
func fetchNearbyMetars(client *http.Client, lat, lon float64) ([]nearbyMetar, error) {
	var out []nearbyMetar
	for _, span := range []float64{1.5, 4} { // ha a közelben kevés az állomás, nagyobb területen keres
		dlon := math.Min(span/math.Max(math.Cos(lat*math.Pi/180), 0.2), 20)
		bbox := fmt.Sprintf("%.3f,%.3f,%.3f,%.3f", math.Max(lat-span, -90), lon-dlon, math.Min(lat+span, 90), lon+dlon)
		var data []metarRecord
		err := getJSON(client, metarURL+"?"+url.Values{"bbox": {bbox}, "format": {"json"}}.Encode(), &data)
		if err != nil && !errors.Is(err, errNoContent) {
			return nil, err
		}
		out = out[:0]
		seen := map[string]bool{}
		for _, r := range data {
			if r.IcaoID == "" || r.RawOb == "" || seen[r.IcaoID] {
				continue
			}
			seen[r.IcaoID] = true
			out = append(out, nearbyMetar{rec: r, distKM: distanceNM(lat, lon, r.Lat, r.Lon) * 1.852})
		}
		if len(out) >= 3 {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].distKM < out[j].distKM })
	return out, nil
}

// nearestMetar – az AUTO beállításhoz: a legközelebbi állomás jelentése.
func nearestMetar(client *http.Client, v LiveValues) (*Metar, error) {
	if !v.HasCenter {
		return nil, nil
	}
	list, err := fetchNearbyMetars(client, v.CenterLat, v.CenterLon)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	m := list[0].rec.toMetar()
	m.Auto = true
	d := round(list[0].distKM, 1)
	m.DistKM = &d
	return m, nil
}

// metarStations – a választólista gyorsítótárral (a beállítások ablaka megnyitáskor és a középpont
// módosításakor kéri; 10 percig ugyanarra a környékre nem kérdezünk újra).
type metarStations struct {
	mu    sync.Mutex
	cache map[string]metarStationsEntry
}

type metarStationsEntry struct {
	at   time.Time
	list []MetarStation
}

const (
	metarStationsTTL   = 10 * time.Minute
	metarStationsLimit = 12
)

func (s *metarStations) get(client *http.Client, lat, lon float64) ([]MetarStation, error) {
	key := fmt.Sprintf("%.1f,%.1f", lat, lon)
	s.mu.Lock()
	if e, ok := s.cache[key]; ok && time.Since(e.at) < metarStationsTTL {
		s.mu.Unlock()
		return e.list, nil
	}
	s.mu.Unlock()
	near, err := fetchNearbyMetars(client, lat, lon)
	if err != nil {
		return nil, err
	}
	list := []MetarStation{}
	for _, n := range near {
		if len(list) == metarStationsLimit {
			break
		}
		list = append(list, MetarStation{ICAO: n.rec.IcaoID, Name: shortStationName(n.rec.Name), DistKM: round(n.distKM, 1)})
	}
	s.mu.Lock()
	if s.cache == nil || len(s.cache) > 100 {
		s.cache = map[string]metarStationsEntry{}
	}
	s.cache[key] = metarStationsEntry{at: time.Now(), list: list}
	s.mu.Unlock()
	return list, nil
}
