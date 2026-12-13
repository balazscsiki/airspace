package main

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config – minden beállítás környezeti változóból jön; ezeket egy env fájl is megadhatja
// (alapból a munkakönyvtár .env fájlja, vagy amit a -config kapcsoló / FT_CONFIG_FILE megad).
type Config struct {
	Listen string

	// A felületről is módosítható értékek (középpont, sugár, METAR, váltási idő): a .env / környezet adja
	// az alapjukat (Defaults), a futó értéküket a Live tartja (lásd settings.go).
	Defaults         LiveValues
	Live             *Live
	SettingsFile     string
	SettingsEditable bool
	SatelliteEnabled bool // EUMETSAT műholdképek: felhőréteg és élő műholdkép térkép
	GeocodeEnabled   bool // helykeresés (város/cím → koordináta) a beállításokban

	MapZoom float64 // 0 = automatikus: a térkép a figyelt kört tölti ki

	ADSBURL          string
	AircraftPoll     time.Duration
	FrontendPoll     time.Duration
	TrailPoints      int
	StaleAfter       time.Duration
	ListSize         int
	HoldSeconds      float64
	RotateSkipGround bool
	IdleRecenter     time.Duration // 0 = kikapcsolva

	WeatherPoll time.Duration

	LookupEnabled bool
	CacheDir      string

	TileLayers   []TileLayer // a kínált térképek és felirat-rétegeik (lásd layers.go)
	DefaultLayer string
	TileMaxZoom  int
	TileCacheDir string

	BrightnessEnabled bool
	BacklightDir      string
	MinBrightness     int
	BrightnessFile    string // az automatikus fényerő beállításai

	UserAgent string
}

// loadDotEnv fejlesztéshez: a .env sorait betölti, de a már beállított változókat nem írja felül.
func loadDotEnv(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if _, set := os.LookupEnv(k); !set {
			os.Setenv(k, v)
		}
	}
	return sc.Err()
}

type envParser struct{ errs []string }

func (p *envParser) str(name, def string) string {
	if v, ok := os.LookupEnv(name); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func (p *envParser) float(name string, def float64) float64 {
	v := p.str(name, "")
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		p.errs = append(p.errs, fmt.Sprintf("%s=%q nem szám", name, v))
		return def
	}
	return f
}

func (p *envParser) int(name string, def int) int {
	return int(p.float(name, float64(def)))
}

func (p *envParser) bool(name string, def bool) bool {
	v := strings.ToLower(p.str(name, ""))
	if v == "" {
		return def
	}
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func (p *envParser) seconds(name string, def float64) time.Duration {
	return time.Duration(p.float(name, def) * float64(time.Second))
}

// LoadConfig – a beállítások betöltése. configFile: env fájl útvonala; üresen az FT_CONFIG_FILE,
// végül a munkakönyvtár .env fájlja (ez utóbbi hiánya nem hiba).
func LoadConfig(configFile string) (*Config, error) {
	if configFile == "" {
		configFile = os.Getenv("FT_CONFIG_FILE")
	}
	if configFile != "" {
		if err := loadDotEnv(configFile); err != nil {
			return nil, fmt.Errorf("a konfigurációs fájl nem olvasható: %w", err)
		}
	} else {
		loadDotEnv(".env")
	}

	p := &envParser{}
	c := &Config{
		Listen:            p.str("FT_LISTEN", "127.0.0.1:8000"),
		MapZoom:           p.float("FT_MAP_ZOOM", 0),
		ADSBURL:           p.str("FT_ADSB_URL", "https://opendata.adsb.fi/api/v2/lat/{lat}/lon/{lon}/dist/{dist}"),
		AircraftPoll:      p.seconds("FT_AIRCRAFT_POLL_SECONDS", 5),
		FrontendPoll:      p.seconds("FT_FRONTEND_POLL_SECONDS", 3),
		TrailPoints:       p.int("FT_TRAIL_POINTS", 48), // 48 × 5 mp ≈ 4 perc
		StaleAfter:        p.seconds("FT_STALE_SECONDS", 60),
		ListSize:          max(0, p.int("FT_LIST_SIZE", 0)), // 0 = mind (a lista görgethető)
		HoldSeconds:       p.float("FT_HOLD_SECONDS", 45),
		RotateSkipGround:  p.bool("FT_ROTATE_SKIP_GROUND", true),
		IdleRecenter:      p.seconds("FT_IDLE_RECENTER_SECONDS", 90),
		WeatherPoll:       p.seconds("FT_WEATHER_POLL_SECONDS", 600),
		LookupEnabled:     p.bool("FT_LOOKUP_ENABLED", true),
		CacheDir:          p.str("FT_CACHE_DIR", "data/cache"),
		TileMaxZoom:       p.int("FT_TILE_MAX_ZOOM", 13),
		TileCacheDir:      p.str("FT_TILE_CACHE_DIR", "data/tiles"),
		BrightnessEnabled: p.bool("FT_BRIGHTNESS_ENABLED", false),
		BacklightDir:      p.str("FT_BACKLIGHT_DIR", "/sys/class/backlight"),
		MinBrightness:     p.int("FT_MIN_BRIGHTNESS", 5),
		BrightnessFile:    p.str("FT_BRIGHTNESS_FILE", "data/brightness.json"),
		UserAgent:         p.str("FT_USER_AGENT", "airspace-flighttracker/2.0 (personal hobby display)"),
		SettingsFile:      p.str("FT_SETTINGS_FILE", "data/settings.json"),
		SettingsEditable:  p.bool("FT_SETTINGS_EDITABLE", true),
		SatelliteEnabled:  p.bool("FT_SATELLITE_ENABLED", true),
		GeocodeEnabled:    p.bool("FT_GEOCODE_ENABLED", true),
	}
	d := &c.Defaults
	// AUTO = a figyelt terület közepéhez legközelebbi jelentő állomás; NONE = nincs METAR.
	d.MetarStation = strings.ToUpper(p.str("FT_METAR_STATION", metarAuto))
	if d.MetarStation == "NONE" {
		d.MetarStation = ""
	}
	d.RotateSeconds = p.float("FT_ROTATE_SECONDS", 15)
	d.RadarEnabled = p.bool("FT_RADAR_ENABLED", true)
	d.CloudsEnabled = p.bool("FT_CLOUDS_ENABLED", false)

	c.TileLayers, c.DefaultLayer = buildLayers(p)

	// A figyelt terület közepének nincs alapértéke. Ha a .env sem adja meg, a felület induláskor
	// a beállítások ablakában kéri be (és a mentett beállításfájl is megadhatja).
	latSet, lonSet := p.str("FT_CENTER_LAT", "") != "", p.str("FT_CENTER_LON", "") != ""
	switch {
	case latSet && lonSet:
		d.HasCenter = true
		d.CenterLat = p.float("FT_CENTER_LAT", 0)
		d.CenterLon = p.float("FT_CENTER_LON", 0)
	case latSet || lonSet:
		p.errs = append(p.errs, "az FT_CENTER_LAT és az FT_CENTER_LON csak együtt adható meg")
	}

	// A sugarat km-ben add meg (az ADS-B API-k tengeri mérföldet várnak, ezt a lekérés számolja át).
	d.RadiusKM = p.float("FT_RADIUS_KM", 75)
	if p.str("FT_RADIUS_KM", "") == "" && p.str("FT_RADIUS_NM", "") != "" {
		d.RadiusKM = p.float("FT_RADIUS_NM", 0) * 1.852
	}
	if err := d.Validate(); err != nil {
		p.errs = append(p.errs, err.Error())
	}
	if c.MapZoom < 0 {
		c.MapZoom = 0
	}
	// Haladó: a külső API-k címe felülírható (pl. saját adsbdb példány vagy teszt).
	for name, ptr := range map[string]*string{
		"FT_ADSBDB_URL": &adsbdbBase, "FT_OPENMETEO_URL": &openMeteoURL,
		"FT_METAR_URL": &metarURL, "FT_RAINVIEWER_URL": &rainViewerURL, "FT_GEOCODE_URL": &geocodeURL,
	} {
		*ptr = p.str(name, *ptr)
	}
	if c.AircraftPoll < time.Second {
		c.AircraftPoll = time.Second
	}
	if c.IdleRecenter < 0 {
		c.IdleRecenter = 0
	}
	if len(p.errs) > 0 {
		return nil, fmt.Errorf("hibás beállítás: %s", strings.Join(p.errs, "; "))
	}
	c.Live = NewLive(c.Defaults, c.SettingsFile)
	return c, nil
}
