package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// EUMETSAT EUMETView (WMS, kulcs és díj nélkül; forrásmegjelölés: © EUMETSAT). A tesztek felülírhatják.
var eumetsatURL = "https://view.eumetsat.int/geoserver"

const (
	satPollInterval = 5 * time.Minute // az MTG 10 percenként ad új képet
	satKeepTimes    = 2               // ennyi időpont csempéi maradnak a cache-ben (a legújabb és az előző)
	satTileSize     = 256
	mercHalf        = 20037508.342789244
)

// satProduct – egy műholdas termék: a WMS réteg és a felületen használt csempeformátum.
type satProduct struct {
	ns, name string // WMS réteg: ns:name (a rétegenkénti GetCapabilities címe ns/name/wms)
	format   string // a WMS-től kért formátum
	maxZoom  int    // a felbontásnak (1–2 km) megfelelő natív nagyítás; fölötte a böngésző simán nagyítja, a WMS csak kockásan
	clouds   bool   // infravörös kép → áttetsző fehér felhők
}

var satProducts = map[string]satProduct{
	// Infravörös (10,5 µm): éjjel-nappal működik; a hideg (magas, vastag) felhők világosak.
	"clouds": {ns: "mtg_fd", name: "ir105_hrfi", format: "image/png", maxZoom: 7, clouds: true},
	// GeoColour: nappal valódi színes kép, minden felhővel (a köddel is).
	"geocolour": {ns: "mtg_fd", name: "rgb_geocolour", format: "image/jpeg", maxZoom: 7},
}

var (
	satTimeRe    = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$`)
	satDefaultRe = regexp.MustCompile(`<Dimension[^>]*name="time"[^>]*default="([^"]+)"`)
	satRangeRe   = regexp.MustCompile(`<Dimension[^>]*name="time"[^>]*>[^<]*/([0-9T:\-.Z]+)/PT`)
)

// Satellite – a műholdképek legfrissebb időpontja és csempe-proxy lemezes cache-sel.
type Satellite struct {
	cfg    *Config
	client *http.Client
	mu     sync.RWMutex
	times  map[string]string // termék -> legfrissebb időpont (ISO, Z)
	prev   map[string]string // termék -> az előző időpont (a még régi címet kérő felületeknek)
}

func NewSatellite(cfg *Config, client *http.Client) *Satellite {
	return &Satellite{cfg: cfg, client: client, times: map[string]string{}, prev: map[string]string{}}
}

// wanted – mely termékekre van szükség: a felhőréteg a beállítástól, az élő műholdkép a térképlistától függ.
func (s *Satellite) wanted() []string {
	if !s.cfg.SatelliteEnabled {
		return nil
	}
	var out []string
	if s.cfg.Live.Get().CloudsEnabled {
		out = append(out, "clouds")
	}
	for _, l := range s.cfg.TileLayers {
		if l.Live != "" {
			out = append(out, l.Live)
		}
	}
	return out
}

// Times – a felületnek: termék -> legfrissebb időpont.
func (s *Satellite) Times() map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]string, len(s.times))
	for k, v := range s.times {
		out[k] = v
	}
	return out
}

func (s *Satellite) latestTime(p satProduct) (string, error) {
	u := fmt.Sprintf("%s/%s/%s/wms?service=WMS&version=1.3.0&request=GetCapabilities", eumetsatURL, p.ns, p.name)
	resp, err := s.client.Get(u)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	var t string
	if m := satDefaultRe.FindSubmatch(body); m != nil {
		t = string(m[1])
	} else if m := satRangeRe.FindSubmatch(body); m != nil {
		t = string(m[1])
	}
	t = normalizeSatTime(t)
	if !satTimeRe.MatchString(t) {
		return "", fmt.Errorf("nincs időpont a válaszban")
	}
	return t, nil
}

// normalizeSatTime – "2026-12-05T12:40:00.000Z" → "2026-12-05T12:40:00Z".
func normalizeSatTime(t string) string {
	if i := strings.IndexByte(t, '.'); i > 0 && strings.HasSuffix(t, "Z") {
		return t[:i] + "Z"
	}
	return t
}

func (s *Satellite) pollOnce() {
	for _, id := range s.wanted() {
		t, err := s.latestTime(satProducts[id])
		if err != nil {
			log.Printf("műholdkép időpontja (%s) nem kérhető le: %v", id, err)
			continue
		}
		s.mu.Lock()
		if cur := s.times[id]; cur != t {
			if cur != "" {
				s.prev[id] = cur
			}
			s.times[id] = t
		}
		keep := []string{s.times[id], s.prev[id]}
		s.mu.Unlock()
		s.prune(id, keep)
	}
}

// Run – időpont-frissítés 5 percenként; beállításváltáskor (pl. a felhőréteg bekapcsolásakor) azonnal.
func (s *Satellite) Run(ctx context.Context) {
	if !s.cfg.SatelliteEnabled {
		return
	}
	changed := s.cfg.Live.Subscribe()
	for {
		s.pollOnce()
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-time.After(satPollInterval):
		}
	}
}

func (s *Satellite) root(id string) string {
	return filepath.Join(s.cfg.TileCacheDir, "sat-"+id)
}

// prune – a régi időpontok csempéit törli (a legújabb és az előző marad).
func (s *Satellite) prune(id string, keep []string) {
	entries, err := os.ReadDir(s.root(id))
	if err != nil {
		return
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, n := range names {
		if n != satDir(keep[0]) && n != satDir(keep[1]) && len(names) > satKeepTimes {
			os.RemoveAll(filepath.Join(s.root(id), n))
		}
	}
}

// satDir – fájlrendszer-barát mappanév az időpontból (a ':' nem mindenhol megengedett).
func satDir(t string) string { return strings.ReplaceAll(t, ":", "") }

// known – a kért időpontot ismerjük-e (csak a legújabb és az előző kérhető: a proxy ne legyen nyitott archívum).
func (s *Satellite) known(id, t string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return t != "" && (s.times[id] == t || s.prev[id] == t)
}

// Tile – a csempe helyi útvonala és típusa; szükség esetén letölti (és felhővé alakítja).
func (s *Satellite) Tile(id, t string, z, x, y int) (path, contentType string, ok bool) {
	p, exists := satProducts[id]
	n := 1 << z
	if !exists || !s.cfg.SatelliteEnabled || z < 0 || z > p.maxZoom || x < 0 || x >= n || y < 0 || y >= n || !s.known(id, t) {
		return "", "", false
	}
	contentType = "image/png"
	if p.format == "image/jpeg" && !p.clouds {
		contentType = "image/jpeg"
	}
	path = filepath.Join(s.root(id), satDir(t), strconv.Itoa(z), strconv.Itoa(x), strconv.Itoa(y))
	if fileExists(path) {
		return path, contentType, true
	}
	data, err := s.fetch(p, t, z, x, y)
	if err != nil {
		log.Printf("műholdas csempe (%s %s z%d/%d/%d): %v", id, t, z, x, y, err)
		return "", "", false
	}
	if p.clouds {
		if data, err = cloudsFromIR(data); err != nil {
			log.Printf("felhőkép feldolgozása sikertelen: %v", err)
			return "", "", false
		}
	}
	if err := atomicWrite(path, data); err != nil {
		log.Printf("műholdas csempe mentése sikertelen: %v", err)
		return "", "", false
	}
	return path, contentType, true
}

func (s *Satellite) fetch(p satProduct, t string, z, x, y int) ([]byte, error) {
	ext := 2 * mercHalf / float64(int(1)<<z)
	minX, maxY := -mercHalf+float64(x)*ext, mercHalf-float64(y)*ext
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }
	q := url.Values{
		"service": {"WMS"}, "version": {"1.3.0"}, "request": {"GetMap"},
		"layers": {p.ns + ":" + p.name}, "styles": {""}, "crs": {"EPSG:3857"},
		"bbox":  {f(minX) + "," + f(maxY-ext) + "," + f(minX+ext) + "," + f(maxY)},
		"width": {strconv.Itoa(satTileSize)}, "height": {strconv.Itoa(satTileSize)},
		"format": {p.format}, "time": {t},
	}
	if p.format == "image/png" {
		q.Set("transparent", "true")
	}
	resp, err := s.client.Get(eumetsatURL + "/wms?" + q.Encode())
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxTileBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	// A WMS hiba esetén is 200-at adhat XML-lel: csak képet fogadunk el.
	if ct := http.DetectContentType(data); !strings.HasPrefix(ct, "image/") {
		return nil, fmt.Errorf("a válasz nem kép (%s)", ct)
	}
	return data, nil
}

// Az infravörös kép szürkeárnyalata a hőmérséklettel fordítottan arányos: a tenger és a talaj sötét (kb. 25–90),
// a vékony magas felhő 100–140, a vastag, hideg felhőzet 150 fölött. Ebből áttetsző fehér felhő lesz:
// cloudLo alatt teljesen átlátszó, cloudHi fölött majdnem fedő. (Az alacsony, meleg köd az infravörösön nem látszik.)
const (
	cloudLo       = 100
	cloudHi       = 175
	cloudMaxAlpha = 0.85
)

func cloudsFromIR(data []byte) ([]byte, error) {
	src, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	b := src.Bounds()
	dst := image.NewNRGBA(b)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := src.At(x, y)
			if _, _, _, a := c.RGBA(); a == 0 {
				continue // a lemez szélén kívül eső rész
			}
			g := float64(color.GrayModel.Convert(c).(color.Gray).Y)
			t := (g - cloudLo) / (cloudHi - cloudLo)
			if t <= 0 {
				continue
			}
			if t > 1 {
				t = 1
			}
			t = t * t * (3 - 2*t) // smoothstep: lágy szélű felhők
			dst.SetNRGBA(x, y, color.NRGBA{R: 246, G: 249, B: 252, A: uint8(t * cloudMaxAlpha * 255)})
		}
	}
	var out bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&out, dst); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
