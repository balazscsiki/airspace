package main

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const maxTileBytes = 2 << 20

// tileSource – egy térképréteg és a cache-mappája.
type tileSource struct {
	layer TileLayer
	root  string
}

// Tiles – térképcsempe-proxy lemezes cache-sel: egyszer tölti le, utána offline is megy. Rétegenként külön cache.
type Tiles struct {
	cfg     *Config
	client  *http.Client
	sources map[string]*tileSource
}

func NewTiles(cfg *Config, client *http.Client) *Tiles {
	t := &Tiles{cfg: cfg, client: client, sources: map[string]*tileSource{}}
	for _, l := range cfg.TileLayers {
		if l.Live != "" {
			continue // időben változó műholdkép: a Satellite szolgálja ki
		}
		// A forrás URL-jének hash-e a mappanévben: ha egy réteg címe változik, nem keveredik a cache.
		sum := sha1.Sum([]byte(l.URL))
		t.sources[l.ID] = &tileSource{layer: l, root: filepath.Join(cfg.TileCacheDir, l.ID+"-"+hex.EncodeToString(sum[:])[:8])}
	}
	return t
}

func (t *Tiles) maxZoom(src *tileSource) int {
	if src.layer.MaxZoom > 0 {
		return min(t.cfg.TileMaxZoom, src.layer.MaxZoom)
	}
	return t.cfg.TileMaxZoom
}

func (t *Tiles) valid(src *tileSource, z, x, y int) bool {
	n := 1 << z
	return z >= 0 && z <= t.maxZoom(src) && x >= 0 && x < n && y >= 0 && y < n
}

// Get – a csempe helyi útvonala; downloaded = most töltötte le.
func (t *Tiles) Get(layer string, z, x, y int) (path string, downloaded bool, ok bool) {
	src := t.sources[layer]
	if src == nil || !t.valid(src, z, x, y) {
		return "", false, false
	}
	// Kiterjesztés nélkül: a forrás PNG-t és JPEG-et is adhat, a kiszolgáláskor a tartalomból derül ki a típus.
	path = filepath.Join(src.root, strconv.Itoa(z), strconv.Itoa(x), strconv.Itoa(y))
	if fileExists(path) {
		return path, false, true
	}
	u := strings.NewReplacer("{z}", strconv.Itoa(z), "{x}", strconv.Itoa(x), "{y}", strconv.Itoa(y), "{s}", "a").
		Replace(src.layer.URL)
	resp, err := t.client.Get(u)
	if err != nil {
		log.Printf("csempe letöltése sikertelen (%s): %v", u, err)
		return "", false, false
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxTileBytes))
	if err != nil || resp.StatusCode != http.StatusOK || len(data) == 0 {
		log.Printf("csempe HTTP %d: %s", resp.StatusCode, u)
		return "", false, false
	}
	// Csak képet mentünk el: egy HTML/JSON hibaoldal ne kerüljön tartósan a cache-be.
	if ct := http.DetectContentType(data); !strings.HasPrefix(ct, "image/") {
		log.Printf("a csempe nem kép (%s): %s", ct, u)
		return "", false, false
	}
	if err := atomicWrite(path, data); err != nil {
		log.Printf("csempe mentése sikertelen: %v", err)
		return "", false, false
	}
	return path, true, true
}

var errNoSeed = errors.New("ennek a térképnek a szolgáltatója nem engedi a tömeges előtöltést")

// Seed – előre letölti a környék csempéit (offline működéshez), a réteg felirat-rétegével együtt.
func (t *Tiles) Seed(layer string, minZoom, maxZoom int, margin float64, delay time.Duration) error {
	src := t.sources[layer]
	for _, l := range t.cfg.TileLayers {
		if l.ID == layer && l.Live != "" {
			return fmt.Errorf("%s (%s: élő műholdkép, folyamatosan változik)", errNoSeed, layer)
		}
	}
	if src == nil || src.layer.Overlay {
		return fmt.Errorf("ismeretlen térkép: %q", layer)
	}
	if src.layer.NoSeed {
		return fmt.Errorf("%s (%s)", errNoSeed, layer)
	}
	ids := []string{layer}
	if src.layer.Labels != "" {
		ids = append(ids, src.layer.Labels)
	}
	v := t.cfg.Live.Get()
	if !v.HasCenter {
		return errors.New("nincs beállítva a figyelt terület közepe")
	}
	lat, lon := v.CenterLat, v.CenterLon
	rKM := v.RadiusKM * margin
	dlat := rKM / 111.32
	dlon := rKM / (111.32 * math.Cos(lat*math.Pi/180))
	for _, id := range ids {
		total, fresh, failed := 0, 0, 0
		for z := minZoom; z <= min(maxZoom, t.maxZoom(t.sources[id])); z++ {
			x0, y0 := lonLatToTile(lon-dlon, lat+dlat, z)
			x1, y1 := lonLatToTile(lon+dlon, lat-dlat, z)
			for x := x0; x <= x1; x++ {
				for y := y0; y <= y1; y++ {
					_, downloaded, ok := t.Get(id, z, x, y)
					total++
					switch {
					case !ok:
						failed++
					case downloaded:
						fresh++
						time.Sleep(delay)
					}
				}
			}
			log.Printf("%s z%d: eddig %d csempe, ebből %d új, %d hibás", id, z, total, fresh, failed)
		}
	}
	log.Printf("Kész.")
	return nil
}
