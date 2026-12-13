package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg" // a nappali felhőtípus-kép JPEG-ben jön
	"image/png"
	"io"
	"log"
	"math"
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
	day      string // clouds: a nappali felhőtípus-kép (RGB) rétege, ami az alacsony felhőt a hótól is elválasztja
	vis      string // clouds: a nappali, 0,5 km-es látható csatorna; visZoom-tól ez rajzolja a felhők szélét
}

var satProducts = map[string]satProduct{
	// Infravörös (10,5 µm): éjjel-nappal működik; a hideg (magas, vastag) felhők világosak.
	// Nappal a felhőtípus-képpel (Cloud Type RGB) kiegészítve: abban látszik az alacsony rétegfelhő és a köd is.
	"clouds": {ns: "mtg_fd", name: "ir105_hrfi", format: "image/png", maxZoom: 8, clouds: true, day: "rgb_cloudtype", vis: "vis06_hrfi"},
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
	s := &Satellite{cfg: cfg, client: client, times: map[string]string{}, prev: map[string]string{}}
	// A korábbi feldolgozással készült felhőcsempék törlése (sat-clouds, sat-clouds-v2, …).
	if old, _ := filepath.Glob(filepath.Join(cfg.TileCacheDir, "sat-clouds*")); old != nil {
		for _, dir := range old {
			if dir != s.root("clouds") {
				os.RemoveAll(dir)
			}
		}
	}
	return s
}

// satCoverMaxDeg – a műhold alatti ponttól (0°, 0°) mért legnagyobb középponti szög, ameddig a kép használható.
// A korong széle kb. 81°, de ott már nagyon lapos a rálátás. 75°: Európa (Izland és Észak-Skandinávia is),
// Afrika, a Közel-Kelet és az Atlanti-óceán; Délkelet-Ázsia és Amerika kívül esik.
const satCoverMaxDeg = 75.0

// satCovers – látja-e a műhold a pontot.
func satCovers(lat, lon float64) bool {
	c := math.Cos(lat*math.Pi/180) * math.Cos(lon*math.Pi/180)
	return math.Acos(math.Max(-1, math.Min(1, c)))*180/math.Pi <= satCoverMaxDeg
}

// satAvailable – kell-e műholdkép: engedélyezve van, és a figyelt terület a műhold látóterében van
// (középpont nélkül még nem tudjuk, ilyenkor igen).
func satAvailable(cfg *Config) bool {
	if !cfg.SatelliteEnabled {
		return false
	}
	v := cfg.Live.Get()
	return !v.HasCenter || satCovers(v.CenterLat, v.CenterLon)
}

// wanted – mely termékekre van szükség: a felhőréteg a beállítástól, az élő műholdkép a térképlistától függ.
func (s *Satellite) wanted() []string {
	if !satAvailable(s.cfg) {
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

// pollOnce – a termékek legújabb időpontja; false, ha valamelyik nem kérhető le.
func (s *Satellite) pollOnce() bool {
	ok := true
	for _, id := range s.wanted() {
		t, err := s.latestTime(satProducts[id])
		if err != nil {
			log.Printf("műholdkép időpontja (%s) nem kérhető le: %v", id, err)
			ok = false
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
	return ok
}

// Run – időpont-frissítés 5 percenként (hiba után percenként); beállításváltáskor (pl. a felhőréteg bekapcsolásakor) azonnal.
func (s *Satellite) Run(ctx context.Context) {
	if !s.cfg.SatelliteEnabled {
		return
	}
	changed := s.cfg.Live.Subscribe()
	for {
		ok := s.pollOnce()
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-time.After(nextPoll(satPollInterval, !ok)):
		}
	}
}

func (s *Satellite) root(id string) string {
	if satProducts[id].clouds {
		return filepath.Join(s.cfg.TileCacheDir, "sat-"+id+"-v"+cloudsVersion) // új feldolgozás: új gyorsítótár
	}
	return filepath.Join(s.cfg.TileCacheDir, "sat-"+id)
}

// cloudsVersion – a felhőfeldolgozás változata: ha a felhőkép előállítása megváltozik, ezt növelni kell. A szerver
// új könyvtárba menti a csempéket, a böngésző pedig új URL-t kap (a csempék egy napig a böngésző gyorsítótárában
// maradnak, az időpont alapján „változatlannak” jelölve).
const cloudsVersion = "3"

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
	pad := 0
	if p.clouds {
		pad = cloudPad(z)
	}
	data, err := s.fetch(p.ns+":"+p.name, p.format, t, z, x, y, pad)
	if err != nil {
		log.Printf("műholdas csempe (%s %s z%d/%d/%d): %v", id, t, z, x, y, err)
		return "", "", false
	}
	if p.clouds {
		var day, vis []byte
		if p.day != "" && tileHasDaylight(t, z, x, y) {
			// Ha a nappali kép nem jön le, az infravörös magában is jó (csak az alacsony felhő hiányzik).
			if day, err = s.fetch(p.ns+":"+p.day, "image/jpeg", t, z, x, y, pad); err != nil {
				log.Printf("felhőtípus-kép (%s z%d/%d/%d): %v", t, z, x, y, err)
				day = nil
			}
			if day != nil && p.vis != "" && z >= visZoom {
				if vis, err = s.fetch(p.ns+":"+p.vis, "image/png", t, z, x, y, pad); err != nil {
					log.Printf("látható csatorna (%s z%d/%d/%d): %v", t, z, x, y, err)
					vis = nil
				}
			}
		}
		if data, err = cloudsFromIR(data, day, vis, z, pad); err != nil {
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

// fetch – a csempe képe a WMS-ből; pad > 0 esetén minden oldalán pad képpontnyi szegéllyel (a szűrők így a
// csempe szélén is látják a szomszédos képpontokat, és nem lesz varrat a csempék között).
func (s *Satellite) fetch(layer, format, t string, z, x, y, pad int) ([]byte, error) {
	ext := 2 * mercHalf / float64(int(1)<<z)
	px := ext / satTileSize
	minX, maxY := -mercHalf+float64(x)*ext-float64(pad)*px, mercHalf-float64(y)*ext+float64(pad)*px
	ext += 2 * float64(pad) * px
	size := strconv.Itoa(satTileSize + 2*pad)
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }
	q := url.Values{
		"service": {"WMS"}, "version": {"1.3.0"}, "request": {"GetMap"},
		"layers": {layer}, "styles": {""}, "crs": {"EPSG:3857"},
		"bbox":  {f(minX) + "," + f(maxY-ext) + "," + f(minX+ext) + "," + f(maxY)},
		"width": {size}, "height": {size},
		"format": {format}, "time": {t},
	}
	if format == "image/png" {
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
// cloudLo alatt teljesen átlátszó, cloudHi fölött majdnem fedő. Az alacsony rétegfelhő és a köd az infravörösön
// majdnem olyan meleg, mint a talaj (és a havas hegyek is ugyanolyan szürkék), ezért ezeket nappal a felhőtípus-kép
// adja: abban a vízfelhő türkiz (zöld és kék is erős), a hó zöld (a kék gyenge), a talaj kék, a tenger fekete.
// A min(zöld, kék) így csak a vízfelhőnél nagy (a 2026. decemberi alpesi és pannon képeken mérve: talaj 30–100,
// a rétegfelhő nagyrészt 110–150; néhány napsütötte hómező is 100 fölé ér, ezért a küszöb 95–140). Éjjel a nappali kép sötét, akkor csak az infravörös számít.
// Alkonyatkor, nagyon alacsony napállásnál a nappali kép elsötétül, és az alacsony felhő elhalványul.
const (
	cloudLo       = 100
	cloudHi       = 175
	dayCloudLo    = 95
	dayCloudHi    = 140
	cloudMaxAlpha = 0.85
)

func smoothstep(v, lo, hi float64) float64 {
	t := (v - lo) / (hi - lo)
	if t <= 0 {
		return 0
	}
	if t > 1 {
		t = 1
	}
	return t * t * (3 - 2*t) // lágy szélű felhők
}

// visZoom – ettől a nagyítástól (kb. 0,6 km/képpont) a nappali felhők szélét a 0,5 km-es látható csatorna adja;
// a felhőtípus-kép (kb. 1 km) itt már csak azt dönti el, hogy a fényes folt felhő-e vagy hó.
const visZoom = 8

// A látható csatornán (vis06) a felhő és a hó is fényes, a talaj és a tenger sötét. A fényesség a napállással
// erősen változik (ugyanaz a rétegfelhő téli délben kb. 100, alkonyat előtt kb. 58), ezért a küszöb csempénként
// önbeálló: a felhőtípus-kép szerint biztos vízfelhő képpontjainak medián fényessége (ref) a teljes felhő, a ref
// visLoFrac-szorosa alatt nincs felhő (a 2026. decemberi alpesi képeken délben ez kb. 70–100). Ha kevés a biztos
// felhőpont, a látható csatornát nem használjuk.
const (
	visLoFrac    = 0.7
	visMinPixels = 200
)

// tileHasDaylight – van-e értelme a nappali képeket letölteni: a csempe közepén a Nap legfeljebb 6°-kal van
// a látóhatár alatt (a csempe 1–3° széles, és alkonyatkor a nappali kép amúgy is elsötétül). Éjjel így csak
// az infravörös képet kérjük le.
func tileHasDaylight(t string, z, x, y int) bool {
	ts, err := time.Parse(time.RFC3339, t)
	if err != nil {
		return true
	}
	n := float64(int(1) << z)
	lon := (float64(x)+0.5)/n*360 - 180
	lat := math.Atan(math.Sinh(math.Pi*(1-2*(float64(y)+0.5)/n))) * 180 / math.Pi
	return sunElevation(lat, lon, ts) > -6
}

// sunElevation – a Nap magassága fokban (egyszerűsített csillagászati képlet, ±1° pontos).
func sunElevation(lat, lon float64, t time.Time) float64 {
	t = t.UTC()
	rad := math.Pi / 180
	d := float64(t.YearDay()-1) + (float64(t.Hour())+float64(t.Minute())/60)/24
	g := 2 * math.Pi / 365 * d
	decl := 0.006918 - 0.399912*math.Cos(g) + 0.070257*math.Sin(g) - 0.006758*math.Cos(2*g) +
		0.000907*math.Sin(2*g) - 0.002697*math.Cos(3*g) + 0.00148*math.Sin(3*g)
	eqt := 229.18 * (0.000075 + 0.001868*math.Cos(g) - 0.032077*math.Sin(g) - 0.014615*math.Cos(2*g) - 0.040849*math.Sin(2*g))
	solarMin := float64(t.Hour()*60+t.Minute()) + eqt + 4*lon
	ha := (solarMin/4 - 180) * rad
	sinEl := math.Sin(lat*rad)*math.Sin(decl) + math.Cos(lat*rad)*math.Cos(decl)*math.Cos(ha)
	return math.Asin(sinEl) / rad
}

// zoomScale – a z7-re hangolt szűrősugarak szorzója (z8-on kétszeres, mert ugyanaz a folt kétszer annyi képpont).
func zoomScale(z int) int {
	if z <= 7 {
		return 1
	}
	return 1 << (z - 7)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// cloudPad – a felhőcsempékhez kért szegély: nagyobb a szűrők együttes sugaránál.
func cloudPad(z int) int { return 12 * zoomScale(z) }

// dayCloudMask – a nappali felhőtípus-képből a vízfelhő erőssége (0–1) képpontonként. A napsütötte hómezők
// apró foltjait (a hegyekben z7-en 1–3 képpont) morfológiai nyitással (minimum, majd maximum) eltüntetjük:
// a rétegfelhő és a köd nagy, összefüggő folt, az megmarad.
func dayCloudMask(img image.Image, r int) []float64 {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	m := make([]float64, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			_, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			m[y*w+x] = smoothstep(float64(min(g, bl)>>8), dayCloudLo, dayCloudHi)
		}
	}
	return boxFilter(boxFilter(m, w, h, r, math.Min, 1), w, h, r, math.Max, 0)
}

// softBlur – két egymás utáni átlagolás (közel Gauss-elmosás): a négyzetes szűrők és a durva felbontású
// képek kockás széleit lekerekíti.
func softBlur(src []float64, w, h, r int) []float64 {
	if r < 1 {
		return src
	}
	return boxBlur(boxBlur(src, w, h, r), w, h, r)
}

// visMask – a látható csatorna fényessége (0–1) a biztos felhőpontokhoz (cls > 0,8) mérve: felhő vagy hó,
// éles, 0,5 km-es szélekkel. nil, ha nincs elég biztos felhőpont a méréshez.
func visMask(img image.Image, cls []float64) []float64 {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	g := make([]float64, w*h)
	var ref []float64
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*w + x
			g[i] = grayAt(img, b.Min.X+x, b.Min.Y+y)
			if cls[i] > 0.8 {
				ref = append(ref, g[i])
			}
		}
	}
	if len(ref) < visMinPixels {
		return nil
	}
	sort.Float64s(ref)
	hi := ref[len(ref)/2]
	for i := range g {
		g[i] = smoothstep(g[i], visLoFrac*hi, hi)
	}
	return g
}

func grayAt(img image.Image, x, y int) float64 {
	return float64(color.GrayModel.Convert(img.At(x, y)).(color.Gray).Y)
}

// boxFilter – (2r+1)×(2r+1)-es ablakban minimum vagy maximum (szétválasztva: előbb soronként, aztán oszloponként).
// A csempe szélén csak a csempén belüli képpontok számítanak (neutral: a kiinduló érték, minimumnál 1, maximumnál 0).
func boxFilter(src []float64, w, h, r int, f func(a, b float64) float64, neutral float64) []float64 {
	tmp := make([]float64, len(src))
	out := make([]float64, len(src))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := neutral
			for k := max(0, x-r); k <= min(w-1, x+r); k++ {
				v = f(v, src[y*w+k])
			}
			tmp[y*w+x] = v
		}
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := neutral
			for k := max(0, y-r); k <= min(h-1, y+r); k++ {
				v = f(v, tmp[k*w+x])
			}
			out[y*w+x] = v
		}
	}
	return out
}

// boxBlur – (2r+1)×(2r+1)-es átlagolás: az infravörös kép 1,5–2 km-es kockáit simítja el nagyobb nagyításon.
func boxBlur(src []float64, w, h, r int) []float64 {
	tmp := make([]float64, len(src))
	out := make([]float64, len(src))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			s, n := 0.0, 0
			for k := max(0, x-r); k <= min(w-1, x+r); k++ {
				s += src[y*w+k]
				n++
			}
			tmp[y*w+x] = s / float64(n)
		}
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			s, n := 0.0, 0
			for k := max(0, y-r); k <= min(h-1, y+r); k++ {
				s += tmp[k*w+x]
				n++
			}
			out[y*w+x] = s / float64(n)
		}
	}
	return out
}

// cloudsFromIR – az infravörös képből (és ha van, a nappali felhőtípus-képből és a látható csatornából) áttetsző
// fehér felhőréteg. A nappali rész: felhőtípus (felhő-e, nem hó) ∧ látható csatorna (pontos szél).
func cloudsFromIR(data, day, vis []byte, z, pad int) ([]byte, error) {
	src, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	scale := zoomScale(z)
	ir := make([]float64, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := src.At(b.Min.X+x, b.Min.Y+y)
			if _, _, _, a := c.RGBA(); a == 0 {
				continue // a lemez szélén kívül eső rész
			}
			ir[y*w+x] = smoothstep(grayAt(src, b.Min.X+x, b.Min.Y+y), cloudLo, cloudHi)
		}
	}
	// Az infravörös felbontása 1,5–2 km: z7-en 1, z8-on 2–3 képpontos kockák. Ezeket elmossuk.
	ir = softBlur(ir, w, h, scale-1+boolInt(z >= 7))
	var dayMask []float64
	if day != nil {
		if dayImg, _, err := image.Decode(bytes.NewReader(day)); err == nil && dayImg.Bounds() == b {
			dayMask = dayCloudMask(dayImg, 2*scale)
		} // hibás nappali kép: csak az infravörös
	}
	if dayMask != nil {
		var vm []float64
		if vis != nil {
			if visImg, _, err := image.Decode(bytes.NewReader(vis)); err == nil && visImg.Bounds() == b {
				vm = visMask(visImg, dayMask)
			}
		}
		if vm != nil {
			// A besorolás kicsit tágabb és lágy, a pontos szélt a látható csatorna rajzolja meg.
			dayMask = softBlur(boxFilter(dayMask, w, h, scale, math.Max, 0), w, h, scale)
			for i := range dayMask {
				dayMask[i] = math.Min(dayMask[i], vm[i])
			}
		} else {
			dayMask = softBlur(dayMask, w, h, scale) // a nyitás négyzetes sarkai helyett lekerekített foltok
		}
	}
	tw, th := w-2*pad, h-2*pad
	if tw <= 0 || th <= 0 {
		return nil, fmt.Errorf("túl kicsi kép: %dx%d", w, h)
	}
	dst := image.NewNRGBA(image.Rect(0, 0, tw, th))
	for y := 0; y < th; y++ {
		for x := 0; x < tw; x++ {
			i := (y+pad)*w + x + pad
			t := ir[i]
			if dayMask != nil && dayMask[i] > t {
				t = dayMask[i]
			}
			if t <= 0.004 {
				continue
			}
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
