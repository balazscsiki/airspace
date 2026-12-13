package main

import (
	"crypto/sha1"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"log"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

//go:embed web
var webFS embed.FS

// FrontendConfig – a felület beállításai (a sablon JSON-ként beágyazza).
type FrontendConfig struct {
	HasCenter        bool            `json:"has_center"` // false: a felület a beállítások ablakával indul
	CenterLat        float64         `json:"center_lat"`
	CenterLon        float64         `json:"center_lon"`
	RadiusKM         float64         `json:"radius_km"`
	Zoom             float64         `json:"zoom"` // 0 = automatikus (a kör kitölti a térképet)
	Layers           []FrontendLayer `json:"layers"`
	DefaultLayer     string          `json:"default_layer"`
	TileMaxZoom      int             `json:"tile_max_zoom"`
	AircraftPollMS   int64           `json:"aircraft_poll_ms"`
	ListSize         int             `json:"list_size"`
	RotateMS         int64           `json:"rotate_ms"`
	HoldMS           int64           `json:"hold_ms"`
	RotateSkipGround bool            `json:"rotate_skip_ground"`
	IdleRecenterMS   int64           `json:"idle_recenter_ms"` // 0 = kikapcsolva
	LookupEnabled    bool            `json:"lookup_enabled"`
	BrightnessOn     bool            `json:"brightness_enabled"`
	MinBrightness    int             `json:"min_brightness"`
	RadarEnabled     bool            `json:"radar_enabled"`
	CloudsAvailable  bool            `json:"clouds_available"` // EUMETSAT műholdképek engedélyezve
	CloudsVersion    string          `json:"clouds_version"`   // a felhőcsempék URL-jében: új feldolgozásnál új URL
	CloudsEnabled    bool            `json:"clouds_enabled"`
	SettingsRev      int64           `json:"settings_rev"`
	SettingsEditable bool            `json:"settings_editable"`
	GeocodeAvailable bool            `json:"geocode_available"` // helykeresés a beállításokban
}

// FrontendLayer – egy választható térkép a felület számára (a csempék a helyi proxyn keresztül jönnek).
type FrontendLayer struct {
	ID            string         `json:"id"`
	Name          string         `json:"name"`
	URL           string         `json:"url"`
	Attribution   string         `json:"attribution"`
	MaxNativeZoom int            `json:"max_native_zoom"`
	Filter        string         `json:"filter,omitempty"`
	Labels        *FrontendLayer `json:"labels,omitempty"`
	Live          string         `json:"live,omitempty"` // időben változó műholdkép: az URL {time} helyére a legfrissebb időpont kerül
}

func (a *App) frontendLayers() []FrontendLayer {
	byID := map[string]TileLayer{}
	for _, l := range a.cfg.TileLayers {
		byID[l.ID] = l
	}
	conv := func(l TileLayer) FrontendLayer {
		mz := a.cfg.TileMaxZoom
		if l.MaxZoom > 0 {
			mz = min(mz, l.MaxZoom)
		}
		fl := FrontendLayer{ID: l.ID, Name: l.Name, URL: "/tiles/" + l.ID + "/{z}/{x}/{y}.png",
			Attribution: l.Attribution, MaxNativeZoom: mz, Filter: l.Filter}
		if l.Live != "" {
			fl.URL, fl.Live = "/sat/"+l.Live+"/{time}/{z}/{x}/{y}", l.Live
		}
		return fl
	}
	var out []FrontendLayer
	satOK := satAvailable(a.cfg) // a műhold látóterén kívül az élő műholdkép üres lenne: nem kínáljuk
	for _, l := range a.cfg.TileLayers {
		if l.Overlay || (l.Live != "" && !satOK) {
			continue
		}
		fl := conv(l)
		if lbl, ok := byID[l.Labels]; ok {
			lf := conv(lbl)
			fl.Labels = &lf
		}
		out = append(out, fl)
	}
	return out
}

type App struct {
	cfg        *Config
	aircraft   *AircraftPoller
	weather    *WeatherPoller
	lookup     *Lookup
	tiles      *Tiles
	satellite  *Satellite
	geocoder   *Geocoder // nil = nincs helykeresés (FT_GEOCODE_ENABLED=0)
	backlight  Backlight
	autoBright *BrightnessAuto // nil, ha a fényerő nem állítható innen
	page       *template.Template
	static     fs.FS
	version    string // a statikus fájlok hash-e: cache-törés frissítéskor
}

func NewApp(cfg *Config, aircraft *AircraftPoller, weather *WeatherPoller, lookup *Lookup, tiles *Tiles, sat *Satellite) (*App, error) {
	page, err := template.ParseFS(webFS, "web/index.html")
	if err != nil {
		return nil, err
	}
	static, err := fs.Sub(webFS, "web/static")
	if err != nil {
		return nil, err
	}
	h := sha1.New()
	for _, name := range []string{"app.js", "app.css", "i18n.js"} {
		if b, err := fs.ReadFile(static, name); err == nil {
			h.Write(b)
		}
	}
	return &App{
		cfg: cfg, aircraft: aircraft, weather: weather, lookup: lookup, tiles: tiles, satellite: sat,
		backlight: Backlight{dir: cfg.BacklightDir},
		page:      page, static: static, version: hex.EncodeToString(h.Sum(nil))[:10],
	}, nil
}

func (a *App) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", a.index)
	mux.Handle("GET /static/", a.staticHandler())
	mux.HandleFunc("GET /api/aircraft.json", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, a.aircraft.Snapshot())
	})
	mux.HandleFunc("GET /api/weather.json", func(w http.ResponseWriter, r *http.Request) {
		// A műholdképek legfrissebb időpontja is itt megy: a felület ebből rakja össze a csempék címét.
		writeJSON(w, http.StatusOK, weatherResponse{WeatherSnapshot: a.weather.Snapshot(), Satellite: a.satellite.Times()})
	})
	mux.HandleFunc("GET /api/metar-stations", a.metarStations)
	if a.geocoder != nil && a.cfg.SettingsEditable {
		mux.HandleFunc("GET /api/geocode", a.geocode)
	}
	mux.HandleFunc("GET /api/details/{file}", a.details)
	mux.HandleFunc("GET /api/photo/{file}", a.photo)
	if a.cfg.BrightnessEnabled { // csak ott, ahol a backend a kijelző háttérvilágítását vezérli
		mux.HandleFunc("GET /api/brightness", a.brightness)
		mux.HandleFunc("POST /api/brightness", a.brightness)
	}
	mux.HandleFunc("GET /api/settings", a.getSettings)
	mux.HandleFunc("POST /api/settings", a.saveSettings)
	mux.HandleFunc("DELETE /api/settings", a.resetSettings)
	mux.HandleFunc("GET /tiles/{layer}/{z}/{x}/{file}", a.tile)
	mux.HandleFunc("GET /sat/{product}/{time}/{z}/{x}/{y}", a.satTile)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, "ok")
	})
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (a *App) index(w http.ResponseWriter, r *http.Request) {
	rev := a.cfg.Live.Rev() // előbb a verzió: ha közben változik, a felület egyszer újratölt, és kész
	v := a.cfg.Live.Get()
	cfg := FrontendConfig{
		HasCenter: v.HasCenter, CenterLat: v.CenterLat, CenterLon: v.CenterLon, RadiusKM: v.RadiusKM, Zoom: a.cfg.MapZoom,
		Layers: a.frontendLayers(), DefaultLayer: a.cfg.DefaultLayer, TileMaxZoom: a.cfg.TileMaxZoom,
		AircraftPollMS: a.cfg.FrontendPoll.Milliseconds(), ListSize: a.cfg.ListSize,
		RotateMS: int64(v.RotateSeconds * 1000), HoldMS: int64(a.cfg.HoldSeconds * 1000),
		RotateSkipGround: a.cfg.RotateSkipGround, IdleRecenterMS: a.cfg.IdleRecenter.Milliseconds(),
		LookupEnabled: a.cfg.LookupEnabled, BrightnessOn: a.cfg.BrightnessEnabled, MinBrightness: a.cfg.MinBrightness,
		RadarEnabled: v.RadarEnabled, CloudsAvailable: satAvailable(a.cfg), CloudsVersion: cloudsVersion, CloudsEnabled: v.CloudsEnabled && satAvailable(a.cfg),
		SettingsRev: rev, SettingsEditable: a.cfg.SettingsEditable,
		GeocodeAvailable: a.geocoder != nil && a.cfg.SettingsEditable,
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	if err := a.page.Execute(w, map[string]any{"Config": cfg, "V": a.version}); err != nil {
		log.Printf("oldal renderelése sikertelen: %v", err)
	}
}

func (a *App) staticHandler() http.Handler {
	files := http.StripPrefix("/static/", http.FileServer(http.FS(a.static)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("v") != "" {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=86400")
		}
		files.ServeHTTP(w, r)
	})
}

// fileParam – "4ca87c.json" → "4ca87c" (a megadott kiterjesztéssel).
func fileParam(r *http.Request, ext string) (string, bool) {
	return strings.CutSuffix(r.PathValue("file"), ext)
}

func (a *App) details(w http.ResponseWriter, r *http.Request) {
	hexID, ok := fileParam(r, ".json")
	hexID = strings.ToLower(hexID)
	if !ok || !hexRe.MatchString(hexID) {
		http.NotFound(w, r)
		return
	}
	if !a.cfg.LookupEnabled {
		writeJSON(w, http.StatusOK, LookupResult{Hex: hexID})
		return
	}
	res, err := a.lookup.Get(hexID, r.URL.Query().Get("callsign"))
	if err != nil {
		log.Printf("részletek lekérése sikertelen (%s): %v", hexID, err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "nem elérhető"})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *App) photo(w http.ResponseWriter, r *http.Request) {
	hexID, ok := fileParam(r, ".jpg")
	if !ok {
		http.NotFound(w, r)
		return
	}
	path, ok := a.lookup.Photo(hexID)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=604800")
	http.ServeFile(w, r, path)
}

func (a *App) brightness(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		// {"percent": 40} – kézi állítás; {"auto": true, "day": 80, "night": 15} – automatika
		var body struct {
			Percent *float64 `json:"percent"`
			Auto    *bool    `json:"auto"`
			Day     *float64 `json:"day"`
			Night   *float64 `json:"night"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&body); err != nil || (body.Percent == nil && body.Auto == nil) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "percent vagy auto mező kell"})
			return
		}
		var err error
		if body.Auto != nil && a.autoBright != nil {
			s := a.autoBright.Get()
			s.Auto = *body.Auto
			if body.Day != nil {
				s.Day = int(*body.Day)
			}
			if body.Night != nil {
				s.Night = int(*body.Night)
			}
			_, err = a.autoBright.Set(s)
		} else if body.Percent != nil {
			err = a.backlight.Set(int(*body.Percent), a.cfg.MinBrightness)
		}
		if err != nil {
			status := http.StatusServiceUnavailable
			if errors.Is(err, errNoBacklight) {
				status = http.StatusOK
			}
			writeJSON(w, status, map[string]any{"available": false, "error": err.Error()})
			return
		}
	}
	p, err := a.backlight.Percent()
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"available": false, "error": err.Error()})
		return
	}
	out := map[string]any{"available": true, "percent": p}
	if a.autoBright != nil {
		s := a.autoBright.Get()
		out["auto"], out["day"], out["night"] = s.Auto, s.Day, s.Night
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *App) tile(w http.ResponseWriter, r *http.Request) {
	yStr, ok := fileParam(r, ".png")
	z, errZ := strconv.Atoi(r.PathValue("z"))
	x, errX := strconv.Atoi(r.PathValue("x"))
	y, errY := strconv.Atoi(yStr)
	if !ok || errZ != nil || errX != nil || errY != nil {
		http.NotFound(w, r)
		return
	}
	path, _, ok := a.tiles.Get(r.PathValue("layer"), z, x, y)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=604800")
	http.ServeFile(w, r, path) // a Content-Type a fájl tartalmából (PNG vagy JPEG)
}

// metarStations – a beállítások METAR-választójához: a megadott pont körüli, éppen jelentő állomások.
func (a *App) metarStations(w http.ResponseWriter, r *http.Request) {
	lat, errLat := strconv.ParseFloat(r.URL.Query().Get("lat"), 64)
	lon, errLon := strconv.ParseFloat(r.URL.Query().Get("lon"), 64)
	if errLat != nil || errLon != nil || math.Abs(lat) > 85 || math.Abs(lon) > 180 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "érvénytelen koordináta"})
		return
	}
	list, err := a.weather.MetarStations(lat, lon)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": shortError(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stations": list})
}

// geocode – helykeresés a beállításokhoz: ?q=város vagy cím&lang=en.
func (a *App) geocode(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len([]rune(q)) < 2 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "túl rövid keresés"})
		return
	}
	lang := r.URL.Query().Get("lang")
	if !langRe.MatchString(lang) {
		lang = ""
	}
	places, err := a.geocoder.Search(q, lang)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": shortError(err), "error_code": errorCode(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"places": places})
}

var langRe = regexp.MustCompile(`^[a-z]{2}$`)

type weatherResponse struct {
	WeatherSnapshot
	Satellite map[string]string `json:"satellite"` // termék -> legfrissebb időpont (pl. "clouds", "geocolour")
}

// satTile – műholdas csempe; az időpont a címben van, így a böngésző nyugodtan cache-elheti.
func (a *App) satTile(w http.ResponseWriter, r *http.Request) {
	z, errZ := strconv.Atoi(r.PathValue("z"))
	x, errX := strconv.Atoi(r.PathValue("x"))
	y, errY := strconv.Atoi(r.PathValue("y"))
	if errZ != nil || errX != nil || errY != nil {
		http.NotFound(w, r)
		return
	}
	path, ct, ok := a.satellite.Tile(r.PathValue("product"), r.PathValue("time"), z, x, y)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=86400, immutable")
	http.ServeFile(w, r, path)
}

// --- beállítások (⚙ menü)

type settingsResponse struct {
	Values     LiveValues `json:"values"`
	Defaults   LiveValues `json:"defaults"` // a .env értékei (a "Visszaállítás" ezekre áll vissza)
	Customized bool       `json:"customized"`
	Editable   bool       `json:"editable"`
	Rev        int64      `json:"rev"`
}

func (a *App) settingsState() settingsResponse {
	return settingsResponse{Values: a.cfg.Live.Get(), Defaults: a.cfg.Defaults, Customized: a.cfg.Live.Customized(),
		Editable: a.cfg.SettingsEditable, Rev: a.cfg.Live.Rev()}
}

func (a *App) getSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.settingsState())
}

// settingsWritable – írható-e a beállítás. A JSON Content-Type kötelező: más weboldalról a böngésző ilyen
// kérést csak CORS-engedéllyel küldhet, így egy idegen oldal nem tudja átállítani a kijelzőt.
func (a *App) settingsWritable(w http.ResponseWriter, r *http.Request) bool {
	if !a.cfg.SettingsEditable {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "a beállítások zárolva vannak (FT_SETTINGS_EDITABLE=0)"})
		return false
	}
	if r.Method != http.MethodDelete && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "application/json kell"})
		return false
	}
	if r.Method == http.MethodDelete && r.Header.Get("X-Requested-With") == "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "hiányzó X-Requested-With fejléc"})
		return false
	}
	return true
}

func (a *App) saveSettings(w http.ResponseWriter, r *http.Request) {
	if !a.settingsWritable(w, r) {
		return
	}
	var v LiveValues
	dec := json.NewDecoder(io.LimitReader(r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "hibás kérés"})
		return
	}
	if err := a.cfg.Live.Set(v); err != nil {
		resp := map[string]any{"error": err.Error()}
		var ve *ValidationError
		if errors.As(err, &ve) {
			resp["fields"] = ve.Fields // a felület ezek alapján, a saját nyelvén írja ki a hibát
		}
		writeJSON(w, http.StatusBadRequest, resp)
		return
	}
	log.Printf("beállítások módosítva a felületről: %+v", a.cfg.Live.Get())
	writeJSON(w, http.StatusOK, a.settingsState())
}

func (a *App) resetSettings(w http.ResponseWriter, r *http.Request) {
	if !a.settingsWritable(w, r) {
		return
	}
	if err := a.cfg.Live.Reset(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	log.Printf("beállítások visszaállítva a .env értékeire")
	writeJSON(w, http.StatusOK, a.settingsState())
}
