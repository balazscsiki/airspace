// Légtér (airspace) – repülőkövető kijelző: bármilyen eszközön böngészőből használható.
// Egyetlen bináris: ADS-B és időjárás lekérés, JSON API, térkép- és fotó-cache, opcionális fényerő, a felület kiszolgálása.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"
)

var version = "dev" // fordításkor: -ldflags "-X main.version=..."

func main() {
	log.SetFlags(0) // a journald amúgy is időbélyegez
	configFile := flag.String("config", "", "env formátumú konfigurációs fájl (alapból FT_CONFIG_FILE, majd ./.env)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "használat: airspace [-config FÁJL] [serve | seed-tiles [-max-zoom N] | version]\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	cmd, args := "serve", flag.Args()
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	if cmd == "version" {
		fmt.Println(version)
		return
	}

	cfg, err := LoadConfig(*configFile)
	if err != nil {
		log.Fatal(err)
	}
	client := newHTTPClient(cfg.UserAgent)

	switch cmd {
	case "serve":
		serve(cfg, client)
	case "seed-tiles":
		fsFlags := flag.NewFlagSet("seed-tiles", flag.ExitOnError)
		minZoom := fsFlags.Int("min-zoom", 6, "legkisebb nagyítás")
		maxZoom := fsFlags.Int("max-zoom", 11, "legnagyobb nagyítás")
		margin := fsFlags.Float64("margin", 1.3, "a sugár szorzója")
		delay := fsFlags.Duration("delay", 200*time.Millisecond, "szünet új letöltések között")
		layer := fsFlags.String("layer", cfg.DefaultLayer, "melyik térképet töltse elő (FT_MAP_LAYERS azonosító)")
		fsFlags.Parse(args)
		if err := NewTiles(cfg, client).Seed(*layer, *minZoom, *maxZoom, *margin, *delay); err != nil {
			log.Fatal(err)
		}
	default:
		fmt.Fprintf(os.Stderr, "ismeretlen parancs: %s\n", cmd)
		flag.Usage()
		os.Exit(2)
	}
}

func serve(cfg *Config, client *http.Client) {
	ctx := context.Background()
	aircraft := NewAircraftPoller(cfg, client)
	weather := NewWeatherPoller(cfg, client)
	go aircraft.Run(ctx)
	go weather.Run(ctx)
	sat := NewSatellite(cfg, client)
	go sat.Run(ctx)

	app, err := NewApp(cfg, aircraft, weather, NewLookup(cfg, client), NewTiles(cfg, client), sat)
	if err == nil && cfg.GeocodeEnabled {
		app.geocoder = NewGeocoder(client)
	}
	if err == nil && cfg.BrightnessEnabled {
		app.autoBright = NewBrightnessAuto(cfg, app.backlight)
		go app.autoBright.Run(ctx)
	}
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           app.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("airspace %s – figyel: http://%s", version, cfg.Listen)
	if v := cfg.Live.Get(); v.HasCenter {
		log.Printf("középpont: %.5f, %.5f · sugár: %.0f km · METAR: %q · ADS-B: %s", v.CenterLat, v.CenterLon, v.RadiusKM, v.MetarStation, cfg.ADSBURL)
	} else {
		log.Printf("nincs beállítva a figyelt terület közepe: nyisd meg a felületet, és add meg a ⚙ menüben (vagy FT_CENTER_LAT / FT_CENTER_LON)")
	}
	log.Fatal(srv.ListenAndServe())
}
