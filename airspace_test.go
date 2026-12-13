package main

import (
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testConfig(t *testing.T) *Config {
	t.Helper()
	dir := t.TempDir()
	defaults := LiveValues{HasCenter: true, CenterLat: 47.4979, CenterLon: 19.0402, RadiusKM: 74,
		RotateSeconds: 8, RadarEnabled: true}
	return &Config{
		Defaults: defaults, Live: NewLive(defaults, filepath.Join(dir, "settings.json")), SettingsEditable: true,
		MapZoom:      9,
		AircraftPoll: time.Second, FrontendPoll: 3 * time.Second, TrailPoints: 3, StaleAfter: time.Minute,
		ListSize: 8, HoldSeconds: 45, RotateSkipGround: true,
		WeatherPoll: time.Minute, LookupEnabled: true,
		CacheDir: filepath.Join(dir, "cache"), TileCacheDir: filepath.Join(dir, "tiles"), TileMaxZoom: 13,
		BacklightDir: filepath.Join(dir, "backlight"), MinBrightness: 5, UserAgent: "test", BrightnessFile: filepath.Join(dir, "brightness.json"),
		BrightnessEnabled: true, IdleRecenter: 90 * time.Second,
		TileLayers: builtinTestLayers(), DefaultLayer: "dark",
	}
}

// clearFTEnv – a tesztek ne függjenek a gépen beállított FT_* változóktól.
// A LoadConfig a fájlból olvasott értékeket a környezetbe írja, ezért a teszt végén az eredeti állapot visszaáll.
func clearFTEnv(t *testing.T) {
	t.Helper()
	saved := map[string]string{}
	unsetFT := func() {
		for _, kv := range os.Environ() {
			if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "FT_") {
				os.Unsetenv(k)
			}
		}
	}
	for _, kv := range os.Environ() {
		if k, v, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "FT_") {
			saved[k] = v
		}
	}
	unsetFT()
	wd, _ := os.Getwd()
	os.Chdir(t.TempDir()) // ne olvassa be a projekt .env fájlját
	t.Cleanup(func() {
		os.Chdir(wd)
		unsetFT()
		for k, v := range saved {
			os.Setenv(k, v)
		}
	})
}

// Középpont nélkül is elindul (a felület kéri be), de félig megadott vagy hibás érték hiba.
func TestConfigCenter(t *testing.T) {
	clearFTEnv(t)
	c, err := LoadConfig("")
	if err != nil || c.Defaults.HasCenter || c.Live.Get().HasCenter {
		t.Fatalf("középpont nélkül el kell indulnia, beállítatlan középponttal: %v %+v", err, c)
	}
	if c.Defaults.RotateSeconds != 15 || !c.Defaults.RadarEnabled || c.Defaults.RadiusKM != 75 || !c.SettingsEditable {
		t.Fatalf("alapértékek: %+v", c.Defaults)
	}
	os.Setenv("FT_CENTER_LAT", "47.5")
	if _, err := LoadConfig(""); err == nil || !strings.Contains(err.Error(), "FT_CENTER_LON") {
		t.Fatalf("félig megadott középpontra hibát kell adni: %v", err)
	}
	os.Setenv("FT_CENTER_LON", "abc")
	if _, err := LoadConfig(""); err == nil || !strings.Contains(err.Error(), "nem szám") {
		t.Fatalf("hibás számra hibát kell adni: %v", err)
	}
	os.Setenv("FT_CENTER_LON", "200")
	if _, err := LoadConfig(""); err == nil || !strings.Contains(err.Error(), "hosszúság") {
		t.Fatalf("tartományon kívüli értékre hibát kell adni: %v", err)
	}
}

func TestConfigFile(t *testing.T) {
	clearFTEnv(t)
	path := filepath.Join(t.TempDir(), "airspace.env")
	os.WriteFile(path, []byte("# megjegyzés\nFT_CENTER_LAT=48.2\nFT_CENTER_LON=\"16.37\"\nFT_RADIUS_KM=50\nFT_BRIGHTNESS_ENABLED=1\n"), 0o644)
	os.Setenv("FT_RADIUS_KM", "100") // a környezet felülírja a fájlt
	c, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	d := c.Defaults
	if !d.HasCenter || d.CenterLat != 48.2 || d.CenterLon != 16.37 || d.RadiusKM != 100 || !c.BrightnessEnabled || c.MapZoom != 0 ||
		c.Listen != "127.0.0.1:8000" || c.IdleRecenter != 90*time.Second {
		t.Fatalf("hibás konfiguráció: %+v", c)
	}
	if _, err := LoadConfig(filepath.Join(t.TempDir(), "nincs.env")); err == nil {
		t.Fatal("nem létező konfigurációs fájlra hibát kell adni")
	}
	os.Setenv("FT_CONFIG_FILE", path)
	os.Unsetenv("FT_CENTER_LAT") // az előző LoadConfig beállította
	os.Unsetenv("FT_CENTER_LON")
	if c, err := LoadConfig(""); err != nil || c.Defaults.CenterLat != 48.2 {
		t.Fatalf("FT_CONFIG_FILE: %v %+v", err, c)
	}
}

// builtinTestLayers – a beépített rétegek, ahogy a buildLayers alapbeállítással adja.
func builtinTestLayers() []TileLayer {
	layers, _ := buildLayers(&envParser{})
	return layers
}

func TestBuildLayers(t *testing.T) {
	clearFTEnv(t)
	p := &envParser{}
	layers, def := buildLayers(p)
	if def != "dark" || len(p.errs) != 0 {
		t.Fatalf("alapértelmezett térkép: %q %v", def, p.errs)
	}
	ids := map[string]bool{}
	for _, l := range layers {
		ids[l.ID] = true
	}
	if !ids["dark-labels"] || !ids["places"] || !ids["osm"] {
		t.Fatalf("hiányzó rétegek: %v", ids)
	}

	os.Setenv("FT_MAP_LAYERS", "satellite, topo")
	os.Setenv("FT_MAP_DEFAULT", "topo")
	p = &envParser{}
	layers, def = buildLayers(p)
	if def != "topo" || len(layers) != 3 || layers[0].ID != "satellite" || layers[1].ID != "places" || len(p.errs) != 0 {
		t.Fatalf("szűrt lista: %q %+v %v", def, layers, p.errs)
	}

	os.Setenv("FT_MAP_LAYERS", "satellite,nincsilyen,dark-labels")
	os.Setenv("FT_MAP_DEFAULT", "dark")
	p = &envParser{}
	buildLayers(p)
	if len(p.errs) != 3 { // ismeretlen, overlay nem választható, az alapértelmezett nincs a listában
		t.Fatalf("hibákat várunk: %v", p.errs)
	}

	os.Unsetenv("FT_MAP_LAYERS")
	os.Unsetenv("FT_MAP_DEFAULT")
	os.Setenv("FT_TILE_URL", "https://tiles.example/{z}/{x}/{y}.png")
	os.Setenv("FT_TILE_FILTER", "darken")
	p = &envParser{}
	layers, def = buildLayers(p)
	if def != "custom" || layers[0].ID != "custom" || layers[0].Filter != "darken" || len(p.errs) != 0 {
		t.Fatalf("saját térkép: %q %+v %v", def, layers[0], p.errs)
	}
}

func TestSeedRespectsPolicy(t *testing.T) {
	cfg := testConfig(t)
	tiles := NewTiles(cfg, http.DefaultClient)
	if err := tiles.Seed("osm", 6, 6, 1, 0); err == nil || !strings.Contains(err.Error(), "előtöltést") {
		t.Fatalf("az OSM-et nem szabad előtölteni: %v", err)
	}
	if err := tiles.Seed("dark-labels", 6, 6, 1, 0); err == nil {
		t.Fatal("felirat-réteget önmagában nem lehet előtölteni")
	}
}

func TestLiveSettings(t *testing.T) {
	cfg := testConfig(t)
	live := cfg.Live
	changed := live.Subscribe()
	rev := live.Rev()

	bad := live.Get()
	bad.CenterLat, bad.RadiusKM, bad.MetarStation, bad.RotateSeconds = 91, 0, "LHBP1", 1
	err := live.Set(bad)
	if err == nil || !strings.Contains(err.Error(), "szélesség") || !strings.Contains(err.Error(), "sugár") ||
		!strings.Contains(err.Error(), "METAR") || !strings.Contains(err.Error(), "váltási") {
		t.Fatalf("hibás értékekre hibát kell adni: %v", err)
	}
	if live.Rev() != rev || live.Customized() {
		t.Fatal("hibás érték nem élesedhet")
	}

	v := live.Get()
	v.CenterLat, v.CenterLon, v.MetarStation, v.RotateSeconds, v.RadarEnabled = 47.4979, 19.0402, " lhbp ", 20, false
	if err := live.Set(v); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	default:
		t.Fatal("a változásról értesíteni kell a pollereket")
	}
	if got := live.Get(); got.MetarStation != "LHBP" || got.CenterLon != 19.0402 || live.Rev() == rev || !live.Customized() {
		t.Fatalf("mentés: %+v", got)
	}
	// Újraindítás után a mentett érték él, nem a .env-é.
	again := NewLive(cfg.Defaults, live.path)
	if got := again.Get(); got.CenterLat != 47.4979 || got.RadarEnabled {
		t.Fatalf("a mentett beállításnak újraindítás után is élnie kell: %+v", got)
	}
	if err := live.Reset(); err != nil || live.Get() != cfg.Defaults || fileExists(live.path) || live.Customized() {
		t.Fatalf("visszaállítás: %v %+v", err, live.Get())
	}
}

func TestNormalizeAircraft(t *testing.T) {
	a := normalizeAircraft(map[string]any{
		"hex": "4CA87C", "flight": "RYR12AB ", "alt_baro": 34000.0, "gs": 450.2, "track": 120.5,
		"baro_rate": -640.0, "squawk": "1000", "lat": 47.6, "lon": 19.2, "seen_pos": 1.2,
	}, 47.4979, 19.0402)
	if a == nil || a.Hex != "4ca87c" || a.Callsign != "RYR12AB" || *a.Alt != 34000 || a.DistNM < 8 || a.DistNM > 11 {
		t.Fatalf("hibás normalizálás: %+v", a)
	}
	g := normalizeAircraft(map[string]any{"hex": "~abc123", "alt_baro": "ground", "lat": 47.43, "lon": 19.26}, 47.4979, 19.0402)
	if g == nil || g.Hex != "abc123" || !g.Ground || *g.Alt != 0 || g.Track != nil {
		t.Fatalf("földön álló gép hibás: %+v", g)
	}
	if normalizeAircraft(map[string]any{"hex": "471f00", "flight": "WZZ1"}, 0, 0) != nil {
		t.Fatal("pozíció nélküli gépet nem szabad visszaadni")
	}
	lp := normalizeAircraft(map[string]any{"hex": "471f01", "lastPosition": map[string]any{"lat": 47.0, "lon": 19.0}}, 47, 19)
	if lp == nil || lp.Lat != 47 {
		t.Fatal("lastPosition nem működik")
	}
}

func TestTrailTracker(t *testing.T) {
	tr := NewTrailTracker(3, time.Minute)
	now := time.Now()
	for i := 0; i < 5; i++ {
		alt := 1000
		a := &Aircraft{Hex: "aaaaaa", Lat: 47 + float64(i)/100, Lon: 19, Alt: &alt}
		tr.Update([]*Aircraft{a}, now)
		if i == 4 && (len(a.Trail) != 3 || a.Trail[2][0] != 47.04) {
			t.Fatalf("nyomvonal: %v", a.Trail)
		}
	}
	tr.Update(nil, now.Add(2*time.Minute))
	if len(tr.trails) != 0 {
		t.Fatal("az elavult nyomvonalnak törlődnie kellett")
	}
}

func TestAircraftPoller(t *testing.T) {
	calls := 0
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 2 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"ac": []any{
			map[string]any{"hex": "4ca87c", "flight": "RYR1", "lat": 47.6, "lon": 19.2, "alt_baro": 30000.0},
			map[string]any{"hex": "4ca87d", "lat": 52.0, "lon": 13.0}, // sugáron kívül
		}})
	}))
	defer src.Close()
	cfg := testConfig(t)
	cfg.ADSBURL = src.URL + "/v2/lat/{lat}/lon/{lon}/dist/{dist}"
	p := NewAircraftPoller(cfg, src.Client())

	list, err := fetchAircraft(cfg, cfg.Live.Get(), p)
	if err != nil || len(list) != 1 {
		t.Fatalf("lekérés: %v, %d gép", err, len(list))
	}
	_, err = fetchAircraft(cfg, cfg.Live.Get(), p)
	if shortError(err) != "HTTP 429" {
		t.Fatalf("429-nek kellett volna jönnie: %v", err)
	}
}

func TestWeather(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/om"):
			w.Write([]byte(`{"current":{"temperature_2m":4.2,"weather_code":3}}`))
		case strings.HasPrefix(r.URL.Path, "/metar"):
			w.Write([]byte(`[{"icaoId":"LHBP","rawOb":"LHBP 021300Z 30008KT","fltCat":"VFR"}]`))
		case strings.HasPrefix(r.URL.Path, "/rv"):
			w.Write([]byte(`{"host":"https://tiles.example","radar":{"past":[{"time":1,"path":"/v2/radar/aaa"},{"time":2,"path":"/v2/radar/bbb"}]}}`))
		}
	}))
	defer srv.Close()
	openMeteoURL, metarURL, rainViewerURL = srv.URL+"/om", srv.URL+"/metar", srv.URL+"/rv"
	cfg := testConfig(t)
	v := cfg.Live.Get()
	v.MetarStation = "LHBP"
	if err := cfg.Live.Set(v); err != nil {
		t.Fatal(err)
	}
	w := NewWeatherPoller(cfg, srv.Client())
	if !w.pollOnce() {
		t.Fatal("a lekérésnek érvényesnek kell lennie")
	}
	s := w.Snapshot()
	if s.Current["temperature_2m"] != 4.2 || s.Metar == nil || s.Metar.FlightCategory != "VFR" ||
		s.Radar == nil || s.Radar.Path != "/v2/radar/bbb" || len(s.Errors) != 0 {
		t.Fatalf("időjárás: %+v", s)
	}
}

func TestLookup(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.RequestURI())
		switch {
		case r.URL.Path == "/v0/aircraft/4CA87C":
			w.Write([]byte(`{"response":{"aircraft":{"type":"737 MAX 8-200","icao_type":"B38M","manufacturer":"Boeing",
				"registration":"EI-HGA","registered_owner":"Ryanair","url_photo":"` + "http://" + r.Host + `/photo.jpg"},
				"flightroute":{"airline":{"name":"Ryanair"},"origin":{"iata_code":"BUD","icao_code":"LHBP","municipality":"Budapest","country_iso_name":"HU","latitude":47.43,"longitude":19.26},
				"destination":{"iata_code":"STN","icao_code":"EGSS","municipality":"London","latitude":51.88,"longitude":0.24}}}}`))
		case strings.HasPrefix(r.URL.Path, "/v0/aircraft/"):
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"response":"unknown aircraft"}`))
		case r.URL.Path == "/v0/callsign/WZZ1":
			w.Write([]byte(`{"response":{"flightroute":{"airline":{"name":"Wizz Air"},"origin":{"iata_code":"BUD"},"destination":{"iata_code":"LTN"}}}}`))
		case r.URL.Path == "/photo.jpg":
			w.Write([]byte("\xff\xd8fakejpeg"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	adsbdbBase = srv.URL + "/v0"
	l := NewLookup(testConfig(t), srv.Client())

	r, err := l.Get("4CA87C", "ryr12ab")
	if err != nil || r.Route == nil || r.Route.Destination.IATA != "STN" || r.Aircraft.Manufacturer != "Boeing" ||
		r.Aircraft.Photo == nil || *r.Aircraft.Photo != "/api/photo/4ca87c.jpg" {
		t.Fatalf("lookup: %v %+v", err, r)
	}
	if o := r.Route.Origin; o.CC != "HU" || o.Lat == nil || *o.Lat != 47.43 || o.Lon == nil || *o.Lon != 19.26 {
		t.Fatalf("a reptér koordinátái kellenek az irány ellenőrzéséhez: %+v", o)
	}
	n := len(calls)
	if _, err := l.Get("4ca87c", "RYR12AB"); err != nil || len(calls) != n {
		t.Fatal("a második lekérésnek a cache-ből kellett jönnie")
	}
	r2, err := l.Get("471f00", "WZZ1")
	if err != nil || r2.Aircraft != nil || r2.Route == nil || r2.Route.Airline != "Wizz Air" {
		t.Fatalf("ismeretlen gép, ismert hívójel: %v %+v", err, r2)
	}
	r3, err := l.Get("471f01", "XXX99")
	if err != nil || r3.Aircraft != nil || r3.Route != nil {
		t.Fatalf("ismeretlen gép és hívójel: %v %+v", err, r3)
	}
	if _, err := l.Get("zzz", ""); err != errBadHex {
		t.Fatal("hibás hexet el kellett volna utasítani")
	}
	if p, ok := l.Photo("4ca87c"); !ok || !fileExists(p) {
		t.Fatal("a fotót le kellett volna tölteni")
	}
	if _, ok := l.Photo("471f00"); ok {
		t.Fatal("fotó nélküli gépnél nem lehet fotó")
	}
}

func TestHandlers(t *testing.T) {
	cfg := testConfig(t)
	dev := filepath.Join(cfg.BacklightDir, "intel_backlight")
	os.MkdirAll(dev, 0o755)
	os.WriteFile(filepath.Join(dev, "max_brightness"), []byte("7500\n"), 0o644)
	os.WriteFile(filepath.Join(dev, "brightness"), []byte("7500\n"), 0o644)

	client := http.DefaultClient
	app, err := NewApp(cfg, NewAircraftPoller(cfg, client), NewWeatherPoller(cfg, client), NewLookup(cfg, client), NewTiles(cfg, client), NewSatellite(cfg, client))
	if err != nil {
		t.Fatal(err)
	}
	h := app.Routes()
	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}

	// A sablonba ágyazott beállításnak érvényes JSON-nak kell lennie (benne HTML-t tartalmazó attribúcióval).
	page := do("GET", "/", "").Body.String()
	m := regexp.MustCompile(`(?s)<script id="ft-config" type="application/json">(.*?)</script>`).FindStringSubmatch(page)
	var fc FrontendConfig
	if m == nil || json.Unmarshal([]byte(m[1]), &fc) != nil || fc.RotateMS != 8000 ||
		len(fc.Layers) == 0 || !strings.Contains(fc.Layers[0].Attribution, "<a href") {
		t.Fatalf("hibás beágyazott konfiguráció: %q", m)
	}
	if !strings.Contains(page, "/static/app.js?v="+app.version) {
		t.Fatal("hiányzik a verziózott app.js")
	}
	for _, p := range []string{"/static/app.js", "/static/vendor/leaflet/leaflet.js", "/static/vendor/leaflet/images/layers.png"} {
		if rec := do("GET", p, ""); rec.Code != 200 {
			t.Fatalf("%s: %d", p, rec.Code)
		}
	}
	if rec := do("GET", "/api/aircraft.json", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"aircraft":[]`) {
		t.Fatalf("aircraft.json: %s", rec.Body)
	}
	if rec := do("GET", "/api/details/zzz.json", ""); rec.Code != 404 {
		t.Fatal("hibás hexre 404 kell")
	}
	if rec := do("GET", "/tiles/dark/99/0/0.png", ""); rec.Code != 404 {
		t.Fatal("érvénytelen csempére 404 kell")
	}
	if rec := do("GET", "/tiles/nincsilyen/1/0/0.png", ""); rec.Code != 404 {
		t.Fatal("ismeretlen térképre 404 kell")
	}
	if rec := do("POST", "/api/brightness", `{"percent":30}`); !strings.Contains(rec.Body.String(), `"percent":30`) {
		t.Fatalf("fényerő: %s", rec.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(dev, "brightness")); string(b) != "2250" {
		t.Fatalf("a fényerő fájlba 2250-nek kellett kerülnie, nem %q", b)
	}
	if rec := do("POST", "/api/brightness", `{"percent":1}`); !strings.Contains(rec.Body.String(), `"percent":5`) {
		t.Fatalf("a minimum 5%%: %s", rec.Body)
	}
	if rec := do("POST", "/api/brightness", `x`); rec.Code != 400 {
		t.Fatal("hibás kérésre 400 kell")
	}
	if rec := do("GET", "/healthz", ""); rec.Body.String() != "ok" {
		t.Fatal("healthz")
	}
	dark := fc.Layers[0]
	if dark.ID != "dark" || dark.URL != "/tiles/dark/{z}/{x}/{y}.png" || dark.Labels == nil ||
		dark.Labels.URL != "/tiles/dark-labels/{z}/{x}/{y}.png" || fc.DefaultLayer != "dark" {
		t.Fatalf("térképrétegek: %+v", fc.Layers)
	}
	for _, l := range fc.Layers {
		if strings.HasSuffix(l.ID, "-labels") || l.ID == "places" {
			t.Fatalf("felirat-réteg nem lehet választható: %s", l.ID)
		}
	}
	if !fc.BrightnessOn || fc.IdleRecenterMS != 90000 || fc.Zoom != 9 {
		t.Fatalf("frontend konfiguráció: %+v", fc)
	}
}

func TestSettingsAPI(t *testing.T) {
	cfg := testConfig(t)
	client := http.DefaultClient
	app, err := NewApp(cfg, NewAircraftPoller(cfg, client), NewWeatherPoller(cfg, client), NewLookup(cfg, client), NewTiles(cfg, client), NewSatellite(cfg, client))
	if err != nil {
		t.Fatal(err)
	}
	h := app.Routes()
	do := func(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		h.ServeHTTP(rec, req)
		return rec
	}
	asJSON := map[string]string{"Content-Type": "application/json"}
	good := `{"has_center":true,"center_lat":47.4979,"center_lon":19.0402,"radius_km":60,"metar_station":"lhbp","rotate_seconds":20,"radar_enabled":false}`

	if rec := do("GET", "/api/settings", "", nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"customized":false`) {
		t.Fatalf("GET: %d %s", rec.Code, rec.Body)
	}
	if rec := do("POST", "/api/settings", good, nil); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("JSON Content-Type nélkül el kell utasítani (CSRF ellen): %d", rec.Code)
	}
	if rec := do("POST", "/api/settings", `{"has_center":true,"center_lat":95,"center_lon":0,"radius_km":60,"rotate_seconds":20}`, asJSON); rec.Code != 400 ||
		!strings.Contains(rec.Body.String(), "szélesség") || !strings.Contains(rec.Body.String(), `"fields":["center_lat"]`) {
		t.Fatalf("hibás értékre 400 kell: %d %s", rec.Code, rec.Body)
	}
	if rec := do("POST", "/api/settings", `{"center_lat":1,"valami":2}`, asJSON); rec.Code != 400 {
		t.Fatalf("ismeretlen mezőre 400 kell: %d", rec.Code)
	}
	rev := cfg.Live.Rev()
	if rec := do("POST", "/api/settings", good, asJSON); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"customized":true`) {
		t.Fatalf("mentés: %d %s", rec.Code, rec.Body)
	}
	if cfg.Live.Rev() == rev || cfg.Live.Get().MetarStation != "LHBP" {
		t.Fatalf("a mentésnek élesednie kell: %+v", cfg.Live.Get())
	}
	// Az oldal már az új helyszínnel és váltási idővel töltődik be, a gépek listája pedig jelzi az új verziót.
	page := do("GET", "/", "", nil).Body.String()
	if !strings.Contains(page, `"center_lat":47.4979`) || !strings.Contains(page, `"rotate_ms":20000`) || !strings.Contains(page, `"radar_enabled":false`) {
		t.Fatal("az oldalnak az új beállításokat kell tartalmaznia")
	}
	var snap AircraftSnapshot
	json.Unmarshal(do("GET", "/api/aircraft.json", "", nil).Body.Bytes(), &snap)
	if snap.SettingsRev != cfg.Live.Rev() {
		t.Fatalf("settings_rev: %d != %d", snap.SettingsRev, cfg.Live.Rev())
	}

	if rec := do("DELETE", "/api/settings", "", nil); rec.Code != 403 {
		t.Fatalf("X-Requested-With nélkül nem lehet visszaállítani: %d", rec.Code)
	}
	if rec := do("DELETE", "/api/settings", "", map[string]string{"X-Requested-With": "airspace"}); rec.Code != 200 || cfg.Live.Get() != cfg.Defaults {
		t.Fatalf("visszaállítás: %d %s", rec.Code, rec.Body)
	}

	cfg.SettingsEditable = false
	if rec := do("POST", "/api/settings", good, asJSON); rec.Code != 403 {
		t.Fatalf("zárolt beállításra 403 kell: %d", rec.Code)
	}
}

// Fényerő nélkül (alapértelmezés): nincs API, és a felület sem mutat gombot.
func TestBrightnessDisabled(t *testing.T) {
	cfg := testConfig(t)
	cfg.BrightnessEnabled = false
	client := http.DefaultClient
	app, err := NewApp(cfg, NewAircraftPoller(cfg, client), NewWeatherPoller(cfg, client), NewLookup(cfg, client), NewTiles(cfg, client), NewSatellite(cfg, client))
	if err != nil {
		t.Fatal(err)
	}
	h := app.Routes()
	for _, method := range []string{"GET", "POST"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, "/api/brightness", strings.NewReader(`{"percent":30}`)))
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /api/brightness: %d", method, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if !strings.Contains(rec.Body.String(), `"brightness_enabled":false`) {
		t.Fatal("a felületnek tudnia kell, hogy nincs fényerő-állítás")
	}
}

func TestTilesRejectNonImage(t *testing.T) {
	png := "\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/5/") {
			w.Write([]byte(png))
			return
		}
		w.Write([]byte("<html>API key required</html>"))
	}))
	defer srv.Close()
	cfg := testConfig(t)
	cfg.TileLayers = []TileLayer{{ID: "test", URL: srv.URL + "/{z}/{x}/{y}"}}
	tiles := NewTiles(cfg, srv.Client())
	if path, downloaded, ok := tiles.Get("test", 5, 17, 11); !ok || !downloaded || !fileExists(path) {
		t.Fatal("a PNG csempét el kellett volna menteni")
	}
	if _, _, ok := tiles.Get("test", 6, 35, 22); ok {
		t.Fatal("a HTML választ nem szabad csempeként elmenteni")
	}
}

func TestSunElevation(t *testing.T) {
	noon := time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC) // Budapest, téli dél: kb. 19°
	if e := sunElevation(47.5, 19.04, noon); e < 16 || e > 22 {
		t.Errorf("téli dél: %.1f°", e)
	}
	if e := sunElevation(47.5, 19.04, time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC)); e > -40 {
		t.Errorf("éjjel: %.1f°", e)
	}
	if !tileHasDaylight("2026-12-07T11:00:00Z", 7, 68, 45) || tileHasDaylight("2026-12-07T02:00:00Z", 7, 68, 45) {
		t.Error("nappal kell, éjjel nem kell a nappali kép")
	}
}

func TestSatellite(t *testing.T) {
	cfg := testConfig(t)
	cfg.SatelliteEnabled = true
	v := cfg.Live.Get()
	v.CloudsEnabled = true
	if err := cfg.Live.Set(v); err != nil {
		t.Fatal(err)
	}

	latest := "2026-12-05T12:40:00.000Z"
	var getMaps int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mtg_fd/ir105_hrfi/wms", "/mtg_fd/rgb_geocolour/wms":
			w.Write([]byte(`<Layer><Dimension name="time" default="` + latest + `" units="ISO8601">2024-09-23T00:00:00.000Z/` +
				latest + `/PT10M</Dimension></Layer>`))
		case "/wms":
			getMaps++
			if r.URL.Query().Get("time") == "" || r.URL.Query().Get("crs") != "EPSG:3857" {
				t.Errorf("hiányos GetMap: %s", r.URL.RawQuery)
			}
			// A kért méret a szegéllyel együtt; a minták a csempe saját koordinátáiban (x - off).
			size, _ := strconv.Atoi(r.URL.Query().Get("width"))
			off := (size - 256) / 2
			if r.URL.Query().Get("layers") == "mtg_fd:rgb_cloudtype" {
				// nappali felhőtípus-kép: bal negyed alacsony rétegfelhő (türkiz), a második negyed havas hegy (zöld)
				day := image.NewRGBA(image.Rect(0, 0, size, size))
				for y := 0; y < size; y++ {
					for x := 0; x < size; x++ {
						c := color.RGBA{30, 30, 80, 255} // talaj
						switch {
						case x-off < 64:
							c = color.RGBA{40, 135, 130, 255}
						case x-off < 128:
							c = color.RGBA{40, 210, 50, 255}
						}
						day.Set(x, y, c)
					}
				}
				jpeg.Encode(w, day, &jpeg.Options{Quality: 95})
				return
			}
			if r.URL.Query().Get("layers") == "mtg_fd:vis06_hrfi" {
				// látható csatorna: csak a bal 40 képpont fényes – a rétegfelhő széle itt pontosabb, mint a felhőtípus-képen
				vis := image.NewGray(image.Rect(0, 0, size, size))
				for y := 0; y < size; y++ {
					for x := 0; x < size; x++ {
						g := uint8(30)
						if x-off < 40 {
							g = 200
						}
						vis.SetGray(x, y, color.Gray{Y: g})
					}
				}
				png.Encode(w, vis)
				return
			}
			// bal fele meleg talaj (sötét), jobb fele hideg felhő (világos)
			img := image.NewGray(image.Rect(0, 0, size, size))
			for y := 0; y < size; y++ {
				for x := 0; x < size; x++ {
					g := uint8(60)
					if x-off >= 128 {
						g = 200
					}
					img.SetGray(x, y, color.Gray{Y: g})
				}
			}
			png.Encode(w, img)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	old := eumetsatURL
	eumetsatURL = srv.URL
	defer func() { eumetsatURL = old }()

	sat := NewSatellite(cfg, srv.Client())
	sat.pollOnce()
	times := sat.Times()
	if times["clouds"] != "2026-12-05T12:40:00Z" || times["geocolour"] != "2026-12-05T12:40:00Z" {
		t.Fatalf("időpontok: %v", times)
	}

	path, ct, ok := sat.Tile("clouds", times["clouds"], 5, 17, 11)
	if !ok || ct != "image/png" {
		t.Fatalf("felhőcsempe: ok=%v ct=%q", ok, ct)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, a := img.At(10, 10).RGBA(); a < 0xc000 {
		t.Errorf("az alacsony rétegfelhő (nappali kép) is látsszon, alpha=%d", a)
	}
	if _, _, _, a := img.At(100, 10).RGBA(); a != 0 {
		t.Errorf("a talaj és a hó legyen átlátszó, alpha=%d", a)
	}
	if _, _, _, a := img.At(200, 10).RGBA(); a < 0xc000 {
		t.Errorf("a hideg felhő legyen fedő, alpha=%d", a)
	}
	if _, _, ok := sat.Tile("clouds", times["clouds"], 5, 17, 11); !ok || getMaps != 2 {
		t.Errorf("a második kérés a cache-ből jöjjön (GetMap: %d)", getMaps)
	}

	// z8: a látható csatorna is lejön, és az adja a nappali felhő szélét.
	getMaps = 0
	path, _, ok = sat.Tile("clouds", times["clouds"], 8, 135, 90)
	if !ok || getMaps != 3 {
		t.Fatalf("z8 felhőcsempe: ok=%v GetMap=%d", ok, getMaps)
	}
	f, _ = os.Open(path)
	img, err = png.Decode(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, a := img.At(20, 10).RGBA(); a < 0xc000 {
		t.Errorf("z8: a látható csatornán is fényes rétegfelhő látsszon, alpha=%d", a)
	}
	if _, _, _, a := img.At(55, 10).RGBA(); a != 0 {
		t.Errorf("z8: a szélt a látható csatorna adja, alpha=%d", a)
	}

	// Ismeretlen időpont, túl nagy nagyítás, ismeretlen termék: nem kérhető (a proxy ne legyen nyitott archívum).
	for _, c := range []struct {
		id, tm string
		z      int
	}{{"clouds", "2020-01-01T00:00:00Z", 5}, {"clouds", times["clouds"], 12}, {"x", times["clouds"], 5}} {
		if _, _, ok := sat.Tile(c.id, c.tm, c.z, 0, 0); ok {
			t.Errorf("nem kérhető: %+v", c)
		}
	}

	// Új időpont: az előző még kérhető, a két időpontnál régebbi csempék törlődnek.
	first := times["clouds"]
	latest = "2026-12-05T12:50:00.000Z"
	sat.pollOnce()
	if _, _, ok := sat.Tile("clouds", first, 5, 17, 11); !ok {
		t.Error("az előző időpont még kérhető legyen")
	}
	sat.Tile("clouds", "2026-12-05T12:50:00Z", 5, 17, 11)
	latest = "2026-12-05T13:00:00.000Z"
	sat.pollOnce()
	if fileExists(filepath.Join(sat.root("clouds"), satDir(first))) {
		t.Error("a régi időpont csempéi törlődjenek")
	}

	// A felület az időjárás-válaszban kapja meg az időpontokat.
	app, err := NewApp(cfg, NewAircraftPoller(cfg, srv.Client()), NewWeatherPoller(cfg, srv.Client()), NewLookup(cfg, srv.Client()),
		NewTiles(cfg, srv.Client()), sat)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	app.Routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/weather.json", nil))
	var wr struct {
		Satellite map[string]string `json:"satellite"`
	}
	json.Unmarshal(rec.Body.Bytes(), &wr)
	if wr.Satellite["clouds"] != "2026-12-05T13:00:00Z" {
		t.Errorf("weather.json satellite: %s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	app.Routes().ServeHTTP(rec, httptest.NewRequest("GET", "/sat/clouds/2026-12-05T13:00:00Z/5/17/11", nil))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" {
		t.Errorf("/sat csempe: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestMetar(t *testing.T) {
	var bboxCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case q.Get("bbox") != "":
			bboxCalls++
			w.Write([]byte(`[
				{"icaoId":"LOWW","name":"Vienna Intl, WI, AT","lat":48.110,"lon":16.570,"rawOb":"LOWW 051320Z 07006KT 8000 BR OVC006 01/00 Q1033","fltCat":"IFR",
				 "temp":1,"dewp":0,"wdir":70,"wspd":6,"altim":1033,"wxString":"BR","cover":"OVC","clouds":[{"cover":"OVC","base":600}]},
				{"icaoId":"LHBP","name":"Budapest Arpt, BU, HU","lat":47.437,"lon":19.262,"rawOb":"METAR LHBP 051250Z AUTO VRB01KT 9999 NCD 01/M05 Q1032 NOSIG","fltCat":"VFR",
				 "temp":1,"dewp":-5,"wdir":"VRB","wspd":1,"visib":"6+","altim":1032,"cover":"CLR","clouds":[]},
				{"icaoId":"LZIB","name":"Bratislava/Ivanka Arpt, BL, SK","lat":48.17,"lon":17.213,"rawOb":"LZIB 051250Z 00000KT CAVOK 03/M04 Q1031","fltCat":"VFR",
				 "temp":3,"dewp":-4,"wdir":0,"wspd":0,"altim":1031,"cover":"CAVOK","clouds":[]}]`))
		case q.Get("ids") == "KJFK":
			w.Write([]byte(`[{"icaoId":"KJFK","name":"New York/JF Kennedy Intl, NY, US","rawOb":"KJFK 051251Z 31012G22KT 3SM -RA VV005 05/03 A2992",
				"temp":5,"dewp":3,"wdir":310,"wspd":12,"wgst":22,"visib":3,"altim":1013.2,"wxString":"-RA","clouds":[]}]`))
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	old := metarURL
	metarURL = srv.URL
	defer func() { metarURL = old }()

	// Automatikus: a figyelt terület közepéhez (Budapest mellett) legközelebbi állomás.
	cfg := testConfig(t)
	v := cfg.Live.Get()
	v.CenterLat, v.CenterLon, v.MetarStation = 47.4979, 19.0402, "auto"
	if err := cfg.Live.Set(v); err != nil {
		t.Fatal(err)
	}
	if cfg.Live.Get().MetarStation != metarAuto {
		t.Fatalf("az auto nagybetűs AUTO legyen: %q", cfg.Live.Get().MetarStation)
	}
	m, err := nearestMetar(srv.Client(), cfg.Live.Get())
	if err != nil || m == nil || m.Station != "LHBP" || !m.Auto || m.Name != "Budapest" || m.DistKM == nil || *m.DistKM > 20 {
		t.Fatalf("legközelebbi: %+v, %v", m, err)
	}
	d := m.Decoded
	if !d.WindVar || d.WindDir != nil || d.VisM == nil || *d.VisM != 10000 || d.QNH == nil || *d.QNH != 1032 || *d.DewC != -5 {
		t.Errorf("LHBP kibontva: %+v", d)
	}

	// Látás méterben a nyers kódból, felhőréteg, jelenség, CAVOK, szélcsend.
	near, _ := fetchNearbyMetars(srv.Client(), 47.4979, 19.0402)
	byID := map[string]*MetarDecoded{}
	for _, n := range near {
		byID[n.rec.IcaoID] = n.rec.toMetar().Decoded
	}
	if e := byID["LOWW"]; *e.VisM != 8000 || *e.WindDir != 70 || e.Wx != "BR" || len(e.Clouds) != 1 || *e.Clouds[0].BaseFt != 600 {
		t.Errorf("LOWW: %+v", e)
	}
	if e := byID["LZIB"]; !e.Cavok || *e.VisM != 10000 || e.WindDir != nil || e.WindVar {
		t.Errorf("LZIB (CAVOK, szélcsend): %+v", e)
	}

	// Amerikai jelentés: mérföld → méter, széllökés, függőleges látás.
	us, err := fetchMetar(srv.Client(), "KJFK")
	if err != nil || us == nil {
		t.Fatal(err)
	}
	if e := us.Decoded; *e.VisM < 4800 || *e.VisM > 4850 || *e.GustKT != 22 || e.VertVisFt == nil || *e.VertVisFt != 500 {
		t.Errorf("KJFK: %+v", e)
	}

	// A beállítások választólistája távolság szerint, gyorsítótárral.
	app, err := NewApp(cfg, NewAircraftPoller(cfg, srv.Client()), NewWeatherPoller(cfg, srv.Client()), NewLookup(cfg, srv.Client()),
		NewTiles(cfg, srv.Client()), NewSatellite(cfg, srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	get := func(url string) (int, string) {
		rec := httptest.NewRecorder()
		app.Routes().ServeHTTP(rec, httptest.NewRequest("GET", url, nil))
		return rec.Code, rec.Body.String()
	}
	calls := bboxCalls
	code, body := get("/api/metar-stations?lat=47.4979&lon=19.0402")
	var st struct {
		Stations []MetarStation `json:"stations"`
	}
	json.Unmarshal([]byte(body), &st)
	if code != 200 || len(st.Stations) != 3 || st.Stations[0].ICAO != "LHBP" || st.Stations[1].ICAO != "LZIB" || st.Stations[2].Name != "Vienna" {
		t.Errorf("állomáslista: %d %s", code, body)
	}
	get("/api/metar-stations?lat=47.4979&lon=19.0402")
	if bboxCalls != calls+1 {
		t.Errorf("a második kérés a gyorsítótárból jöjjön (%d lekérés)", bboxCalls-calls)
	}
	if code, _ := get("/api/metar-stations?lat=abc&lon=11"); code != http.StatusBadRequest {
		t.Errorf("hibás koordináta: %d", code)
	}
}

func TestGeocode(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.RawQuery)
		w.Write([]byte(`[{"lat":"47.4979094","lon":"19.0403594","name":"Budapest","display_name":"Budapest, Közép-Magyarország, Magyarország"},
			{"lat":"x","lon":"1","name":"rossz"},
			{"lat":"47.50","lon":"19.05","name":"","display_name":"Deák Ferenc tér 1, Budapest, Magyarország"}]`))
	}))
	defer srv.Close()
	geocodeURL = srv.URL + "/search"
	cfg := testConfig(t)
	app, err := NewApp(cfg, NewAircraftPoller(cfg, srv.Client()), NewWeatherPoller(cfg, srv.Client()), NewLookup(cfg, srv.Client()),
		NewTiles(cfg, srv.Client()), NewSatellite(cfg, srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	app.geocoder = NewGeocoder(srv.Client())
	h := app.Routes()

	get := func(q string) (int, []Place) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/geocode?"+q, nil))
		var body struct {
			Places []Place `json:"places"`
		}
		json.Unmarshal(rec.Body.Bytes(), &body)
		return rec.Code, body.Places
	}
	code, places := get("q=Budapest&lang=de")
	if code != 200 || len(places) != 2 || places[0].Name != "Budapest" || places[0].Detail != "Közép-Magyarország, Magyarország" ||
		places[0].Lat != 47.4979094 || places[1].Name != "Deák Ferenc tér 1" {
		t.Fatalf("geocode: %d %+v", code, places)
	}
	if len(calls) != 1 || !strings.Contains(calls[0], "accept-language=de") {
		t.Fatalf("kérés: %v", calls)
	}
	if get("q=++budapest&lang=de"); len(calls) != 1 {
		t.Error("ugyanarra a keresésre a cache-ből kell válaszolni")
	}
	if code, _ := get("q=x"); code != http.StatusBadRequest {
		t.Errorf("túl rövid keresés: %d", code)
	}
}

func TestSatCovers(t *testing.T) {
	for _, c := range []struct {
		name     string
		lat, lon float64
		want     bool
	}{
		{"Budapest", 47.50, 19.04, true}, {"Reykjavík", 64.15, -21.94, true}, {"Tromsø", 69.65, 18.96, true},
		{"Dubai", 25.2, 55.27, true}, {"Kuala Lumpur", 3.15, 101.69, false}, {"New York", 40.71, -74.0, false},
	} {
		if got := satCovers(c.lat, c.lon); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// Alkonyat előtt a látható csatorna sötétebb: a felhő a biztos felhőpontokhoz mérve így is felhő maradjon.
func TestVisMaskAdapts(t *testing.T) {
	for _, bright := range []uint8{100, 58} {
		img := image.NewGray(image.Rect(0, 0, 64, 64))
		cls := make([]float64, 64*64)
		for y := 0; y < 64; y++ {
			for x := 0; x < 64; x++ {
				g := bright / 3 // talaj
				if x < 32 {
					g = bright
					cls[y*64+x] = 1
				}
				img.SetGray(x, y, color.Gray{Y: g})
			}
		}
		m := visMask(img, cls)
		if m == nil || m[10] < 0.99 || m[50] != 0 {
			t.Errorf("fényesség %d: felhő=%v talaj=%v", bright, m != nil && m[10] >= 0.99, m != nil && m[50] == 0)
		}
	}
	if visMask(image.NewGray(image.Rect(0, 0, 64, 64)), make([]float64, 64*64)) != nil {
		t.Error("biztos felhőpont nélkül ne legyen látható-csatornás maszk")
	}
}

// Hiba után (pl. induláskor még nincs hálózat) ne kelljen a teljes időközt kivárni.
func TestNextPoll(t *testing.T) {
	if nextPoll(10*time.Minute, true) != retryAfterError || nextPoll(10*time.Minute, false) != 10*time.Minute ||
		nextPoll(30*time.Second, true) != 30*time.Second {
		t.Error("nextPoll")
	}
}

// Automatikus fényerő: éjjel az éjszakai, nappal a nappali érték; a kézi állítás megmarad, amíg a cél nem változik.
func TestBrightnessAuto(t *testing.T) {
	cfg := testConfig(t)
	v := cfg.Live.Get()
	v.HasCenter, v.CenterLat, v.CenterLon = true, 47.5, 19.04
	if err := cfg.Live.Set(v); err != nil {
		t.Fatal(err)
	}
	dev := filepath.Join(cfg.BacklightDir, "intel_backlight")
	os.MkdirAll(dev, 0o755)
	os.WriteFile(filepath.Join(dev, "max_brightness"), []byte("100\n"), 0o644)
	os.WriteFile(filepath.Join(dev, "brightness"), []byte("100\n"), 0o644)
	b := Backlight{dir: cfg.BacklightDir}
	read := func() int { p, _ := b.Percent(); return p }

	a := NewBrightnessAuto(cfg, b)
	if _, err := a.Set(AutoBrightness{Auto: true, Day: 90, Night: 20}); err != nil {
		t.Fatal(err)
	}
	night := time.Date(2026, 12, 13, 22, 0, 0, 0, time.UTC)
	noon := time.Date(2026, 12, 13, 11, 0, 0, 0, time.UTC)
	dusk := time.Date(2026, 12, 13, 15, 10, 0, 0, time.UTC) // Budapest, december: kb. -3°
	if a.Target(night) != 20 || a.Target(noon) != 90 {
		t.Fatalf("cél: éjjel %d, délben %d", a.Target(night), a.Target(noon))
	}
	if d := a.Target(dusk); d <= 20 || d >= 90 {
		t.Errorf("szürkületkor átmenet kell: %d", d)
	}
	a.apply(night)
	if read() != 20 {
		t.Fatalf("éjjel: %d", read())
	}
	b.Set(50, 5) // kézi állítás
	a.apply(night.Add(time.Minute))
	if read() != 50 {
		t.Errorf("a kézi állítás maradjon meg, amíg a cél nem változik: %d", read())
	}
	a.apply(noon)
	if read() != 90 {
		t.Errorf("nappal: %d", read())
	}

	// A beállítás újraindítás után is megmarad.
	if s := NewBrightnessAuto(cfg, b).Get(); !s.Auto || s.Day != 90 || s.Night != 20 {
		t.Errorf("mentett állapot: %+v", s)
	}
	// Kikapcsolva nem nyúl hozzá.
	a.Set(AutoBrightness{Auto: false, Day: 90, Night: 20})
	b.Set(40, 5)
	a.apply(night)
	if read() != 40 {
		t.Errorf("kikapcsolt automatika: %d", read())
	}
}
