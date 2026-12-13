package main

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// A tesztek felülírhatják őket.
var (
	openMeteoURL  = "https://api.open-meteo.com/v1/forecast"
	metarURL      = "https://aviationweather.gov/api/data/metar"
	rainViewerURL = "https://api.rainviewer.com/public/weather-maps.json"
)

const openMeteoFields = "temperature_2m,relative_humidity_2m,apparent_temperature,weather_code," +
	"cloud_cover,pressure_msl,wind_speed_10m,wind_direction_10m,wind_gusts_10m"

type Radar struct {
	Host string `json:"host"`
	Path string `json:"path"`
	Time int64  `json:"time"`
}

type WeatherSnapshot struct {
	Updated    *float64          `json:"updated"`
	Current    map[string]any    `json:"current"`
	Metar      *Metar            `json:"metar"`
	Radar      *Radar            `json:"radar"`
	Errors     map[string]string `json:"errors"`
	ServerTime float64           `json:"server_time"`
}

func fetchCurrentWeather(client *http.Client, v LiveValues) (map[string]any, error) {
	if !v.HasCenter {
		return map[string]any{}, nil
	}
	q := url.Values{}
	q.Set("latitude", strconv.FormatFloat(v.CenterLat, 'f', -1, 64))
	q.Set("longitude", strconv.FormatFloat(v.CenterLon, 'f', -1, 64))
	q.Set("current", openMeteoFields)
	q.Set("wind_speed_unit", "kmh")
	q.Set("timezone", "auto")
	var data struct {
		Current map[string]any `json:"current"`
	}
	if err := getJSON(client, openMeteoURL+"?"+q.Encode(), &data); err != nil {
		return nil, err
	}
	if data.Current == nil {
		data.Current = map[string]any{}
	}
	return data.Current, nil
}

func fetchRadar(client *http.Client) (*Radar, error) {
	var data struct {
		Host  string `json:"host"`
		Radar struct {
			Past []struct {
				Time int64  `json:"time"`
				Path string `json:"path"`
			} `json:"past"`
		} `json:"radar"`
	}
	if err := getJSON(client, rainViewerURL, &data); err != nil {
		return nil, err
	}
	past := data.Radar.Past
	if len(past) == 0 {
		return nil, nil
	}
	host := data.Host
	if host == "" {
		host = "https://tilecache.rainviewer.com"
	}
	last := past[len(past)-1]
	return &Radar{Host: host, Path: last.Path, Time: last.Time}, nil
}

// WeatherPoller – időjárás, METAR, radar; hiba esetén az előző érték megmarad.
type WeatherPoller struct {
	cfg    *Config
	client *http.Client
	mu     sync.RWMutex
	snap   WeatherSnapshot

	stations metarStations // a beállítások METAR-választójához
	failed   bool          // az utolsó lekérés valamelyik része sikertelen volt: hamarabb próbáljuk újra
}

// retryAfterError – hiba után ennyi idő múlva próbálkozunk újra (pl. ha induláskor még nincs hálózat).
const retryAfterError = time.Minute

// nextPoll – a következő lekérésig hátralévő idő: hiba után legfeljebb retryAfterError.
func nextPoll(interval time.Duration, failed bool) time.Duration {
	if failed && interval > retryAfterError {
		return retryAfterError
	}
	return interval
}

// MetarStations – a pont körüli, éppen jelentő METAR-állomások távolság szerint.
func (w *WeatherPoller) MetarStations(lat, lon float64) ([]MetarStation, error) {
	return w.stations.get(w.client, lat, lon)
}

func NewWeatherPoller(cfg *Config, client *http.Client) *WeatherPoller {
	return &WeatherPoller{cfg: cfg, client: client, snap: WeatherSnapshot{Errors: map[string]string{}}}
}

func (w *WeatherPoller) Snapshot() WeatherSnapshot {
	w.mu.RLock()
	s := w.snap
	w.mu.RUnlock()
	s.ServerTime = nowSeconds()
	return s
}

// pollOnce – egy lekérési kör; false, ha közben megváltoztak a beállítások (az eredményt eldobja).
func (w *WeatherPoller) hasFailed() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.failed
}

func (w *WeatherPoller) pollOnce() bool {
	v, rev := w.cfg.Live.Get(), w.cfg.Live.Rev()
	errs := map[string]string{}
	current, err := fetchCurrentWeather(w.client, v)
	if err != nil {
		log.Printf("időjárás lekérése sikertelen: %v", err)
		errs["current"] = shortError(err)
	}
	var metar *Metar
	var metarErr error
	if v.MetarStation == metarAuto {
		metar, metarErr = nearestMetar(w.client, v) // a figyelt terület közepéhez legközelebbi jelentő állomás
	} else {
		metar, metarErr = fetchMetar(w.client, v.MetarStation)
	}
	if metarErr != nil {
		log.Printf("METAR lekérése sikertelen: %v", metarErr)
		errs["metar"] = shortError(metarErr)
	}
	var radar *Radar
	var radarErr error
	if v.RadarEnabled {
		if radar, radarErr = fetchRadar(w.client); radarErr != nil {
			log.Printf("radar lekérése sikertelen: %v", radarErr)
			errs["radar"] = shortError(radarErr)
		}
	}

	if w.cfg.Live.Rev() != rev {
		return false
	}
	updated := nowSeconds()
	w.mu.Lock()
	defer w.mu.Unlock()
	if err == nil {
		w.snap.Current = current
	}
	if metarErr == nil {
		w.snap.Metar = metar
	}
	if radarErr == nil {
		w.snap.Radar = radar
	}
	w.snap.Errors = errs
	w.snap.Updated = &updated
	w.failed = len(errs) > 0
	return true
}

func (w *WeatherPoller) Run(ctx context.Context) {
	changed := w.cfg.Live.Subscribe()
	for {
		if !w.pollOnce() {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
			// Új helyszín vagy állomás: a régi adat ne maradjon kint, amíg az új meg nem jön.
			w.mu.Lock()
			w.snap = WeatherSnapshot{Errors: map[string]string{}}
			w.mu.Unlock()
		case <-time.After(nextPoll(w.cfg.WeatherPoll, w.hasFailed())):
		}
	}
}
