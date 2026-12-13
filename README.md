# Airspace

**English** · [Magyar](README.hu.md)

A flight-tracking display in the browser. It shows a map of the aircraft flying nearby from live ADS-B data, with:

- trails, and colours by altitude;
- weather, METAR, a rain radar and satellite clouds.

A card cycles through the aircraft and shows each one's photo, type, origin and destination. Tap an aircraft to keep the card on it. The interface comes in English, German or Hungarian, with metric, imperial or aviation units.

The backend is **a single Go binary**. It uses the standard library only, is about 9 MB, and takes about 15 MB of RAM while running. It runs on any machine: a Mac, Linux, a Raspberry Pi or an old tablet. Any browser can open the interface: a laptop, a phone, or a display in kiosk mode. The layout adapts to the screen size and orientation.

```
airspace (one Go process)
 ├─ goroutine: ADS-B every 5 s ───────────► adsb.fi / adsb.lol / your own readsb
 ├─ goroutine: weather every 10 min ──────► Open-Meteo, METAR, RainViewer
 ├─ goroutine: satellite time every 5 min ► EUMETSAT
 └─ HTTP (FT_LISTEN)
      ├─ /                     UI (embedded HTML/JS/CSS + Leaflet)
      ├─ /api/aircraft.json    aircraft + trails (from memory)
      ├─ /api/weather.json     weather, METAR, radar and satellite times (from memory)
      ├─ /api/metar-stations   nearby reporting METAR stations (for the settings)
      ├─ /api/geocode          place search: city or address → coordinates ──► OpenStreetMap Nominatim
      ├─ /api/details/<hex>    type, route ──► adsbdb.com        (disk cache)
      ├─ /api/photo/<hex>.jpg  photo proxy ─► airport-data.com  (disk cache)
      ├─ /api/settings         ⚙ settings (GET / POST / DELETE; saved to FT_SETTINGS_FILE)
      ├─ /api/brightness       brightness (only with FT_BRIGHTNESS_ENABLED=1)
      ├─ /sat/<product>/<time>/z/x/y  satellite tile proxy ► EUMETSAT (disk cache)
      └─ /tiles/<map>/z/x/y.png       map tile proxy ► Esri / OSM / OpenTopoMap (disk cache, per map)
```

## Quick start

You need Go 1.22 or newer (`brew install go`).

```bash
./scripts/fetch-vendor.sh      # download Leaflet (already in the repo; for updates)
go vet ./... && go test ./...  # tests (offline, with mock servers)
cp .env.example .env           # set the centre here, or in the ⚙ menu after start
./scripts/dev.sh               # = go run . serve
```

Then open <http://127.0.0.1:8000/>.

The frontend files are embedded at build time. Restart the server after you change `app.js`, `i18n.js` or the CSS.

### Building for another device

```bash
./scripts/build.sh                                      # for this machine → dist/airspace
GOOS=linux GOARCH=arm64 ./scripts/build.sh              # e.g. Raspberry Pi 4/5
GOOS=linux GOARCH=amd64 GOAMD64=v1 ./scripts/build.sh   # old x86 tablet (Atom, no AVX)
```

To run it:

```bash
airspace -config /path/to/airspace.env serve   # or: FT_CONFIG_FILE=… airspace serve
airspace seed-tiles -max-zoom 11               # pre-download the map of the area (for offline use)
airspace seed-tiles -layer satellite           # pre-download another map (with its label layer)
airspace version
```

Without `-config` or `FT_CONFIG_FILE`, the binary reads `.env` from the working directory, if one exists. Environment variables always override values from the file.

## Settings

**The centre of the watched area** is set in `.env` (`FT_CENTER_LAT`, `FT_CENTER_LON`); `.env.example` starts with central Budapest. If it is empty there, the UI opens the ⚙ Settings dialog at start and asks for it. Until then the server fetches no data.

### ⚙ Settings menu

The ⚙ button in the top-left corner of the map opens the settings.

#### Appearance

The browser remembers these settings, so each device can differ.

- **Layout**:
  - *Side panel* shows the clock, weather, the highlighted aircraft's card and the list of nearby aircraft next to the map.
    - The arrow on the panel-side edge of the map closes the panel; when it is closed, the arrow flips.
    - While the panel is closed, the map uses the full width, and rotation, the clock and detail loading pause.
    - Tapping an aircraft opens the panel again on that aircraft.
  - *Compact* shows only the map, for small screens. A speech bubble next to the highlighted aircraft shows:
    - the operator and the type;
    - where it comes from and where it is going;
    - its altitude and speed.

    Rotation still runs; tap the bubble to pin the aircraft.
- **Map** (see below).
- **Language**: English (default), German or Hungarian.
- **Units**:

  | | Altitude | Speed, wind | Vertical | Distance | Temperature | Pressure | Visibility |
  |---|---|---|---|---|---|---|---|
  | Metric (default) | m | km/h | m/s | km | °C | hPa | m / km |
  | Imperial | ft | mph | ft/min | mi | °F | inHg | mi |
  | Aviation | ft | kt | ft/min | NM | °C | hPa | m / km |

  The units apply everywhere: aircraft data, the list, the bubble, the range rings, the weather, the METAR, and the radius in the settings.
- **Lite mode** is for weak devices such as old tablets. When it is on:
  - The map is fixed to the lightest one, "Dark, no labels": a single layer with no filter and no label layer.
  - Nothing animates: the aircraft swap, the bubble, the panel slide and the helicopter rotor all stand still, and the countdown bar is hidden.
  - Aircraft are not redrawn 15 times per second. They are redrawn only often enough for the fastest visible aircraft to move about 1 pixel per frame, which is 1–2 times per second at normal zoom. They are redrawn at once when you move the map or new data arrives.
  - Updates are less frequent: aircraft every 10 s, weather every 5 min, and the clock and status line every 5 s.

Changing the language, units or lite mode reloads the page. In normal mode, aircraft are drawn at 15 fps, and the browser wakes only when there is something to draw.

#### Area, weather and rotation

These settings are stored on the server, so they apply to every open UI.

- The **centre** of the area. You can:
  - search for a city or address ("Find a place"; with one hit it fills the coordinates at once, otherwise pick from the list);
  - type it, or paste both coordinates at once, e.g. `47.4979, 19.0402`;
  - take it from the current map centre;
  - take it from the browser's location. This only works on `localhost` or HTTPS.
- The **radius**, in the chosen distance unit.
- The **METAR station** (see below).
- The **rotation interval** of the highlighted aircraft.
- The **rain radar** on or off. Radar returns only show where it is raining. A legend in the bottom-left corner explains the colours (light, moderate, heavy, extreme; snow in light blue). RainViewer's free tiles come in one colour scheme only, so the radar is shown translucent to keep the map readable.
- The **cloud layer** on or off (see "Satellite images" below).

The server saves these values to `FT_SETTINGS_FILE` (default `data/settings.json`). They override `.env` and survive restarts. After a save, every open UI (the tablet, for example) reloads itself with the new settings. The **Reset (.env)** button deletes the saved file.

On a display in a public place, `FT_SETTINGS_EDITABLE=0` hides the server-side settings, and the server also refuses changes. The appearance settings remain available.

### METAR

METAR is the standard weather report of an airport, usually issued every 30 or 60 minutes. It covers wind, visibility, cloud base, temperature and pressure. It is a real measurement at the airport, unlike the model weather shown above it.

The panel shows:

- the station and the time of the report;
- a short summary in the UI language and units, e.g. "wind variable 2 km/h · visibility 10 km+ · clear sky · 1 °C (dew point −5 °C) · 1032 hPa";
- the raw report in small print below.

The coloured tag is the flight category (VFR, MVFR, IFR, LIFR); hover over it for an explanation.

In the ⚙ menu you choose the station from a list:

- **Automatic**: the reporting station nearest to the centre of the area. It follows the centre when you change the location.
- One of the nearby reporting stations, with name and distance. The list refreshes when you set the centre.
- Any ICAO code.
- No METAR.

### Aircraft icons

The icon shows the kind of aircraft:

- airliner, or a large wide-body aircraft;
- light aircraft;
- helicopter (with a spinning rotor);
- glider, balloon or drone;
- ground vehicle.

The kind comes from the ADS-B category. If the category is missing, it comes from the type code. The colour shows the altitude.

### Environment variables

| Variable | Default | Description |
|---|---|---|
| `FT_CENTER_LAT`, `FT_CENTER_LON` | none (Budapest in `.env.example`) | Centre of the area (decimal degrees, with a dot). If empty, set it in the ⚙ menu |
| `FT_LISTEN` | `127.0.0.1:8000` | Listen address. `0.0.0.0:8000` makes it reachable from other devices on the local network |
| `FT_RADIUS_KM` | 75 | Radius in km (max. about 460) |
| `FT_MAP_ZOOM` | automatic | Default zoom (steps of 0.5 are allowed). Empty or 0: the circle fills the map on any screen size |
| `FT_METAR_STATION` | `AUTO` | `AUTO` = the nearest reporting station, or an ICAO code (e.g. `EGLL`, `LOWW`), `NONE` = no METAR |
| `FT_IDLE_RECENTER_SECONDS` | 90 | Return to the default view after this many seconds of inactivity (0 = never) |
| `FT_ADSB_URL` | adsb.fi | With `{lat}`, `{lon}`, `{dist}` placeholders; can also be your own readsb/tar1090 `aircraft.json` |
| `FT_AIRCRAFT_POLL_SECONDS` | 5 | How often aircraft data is fetched |
| `FT_TRAIL_POINTS` | 48 | Trail length (points) |
| `FT_LIST_SIZE` | 0 | How many aircraft to list; 0 = all (the list scrolls) |
| `FT_ROTATE_SECONDS` | 15 | Seconds between highlighted-aircraft changes (3–600) |
| `FT_HOLD_SECONDS` | 45 | After a tap, stay on the chosen aircraft this long |
| `FT_ROTATE_SKIP_GROUND` | 1 | Skip aircraft on the ground when rotating |
| `FT_LOOKUP_ENABLED` | 1 | Look up type, photo and route (adsbdb.com) |
| `FT_RADAR_ENABLED` | 1 | Default for the RainViewer radar (changeable in the ⚙ menu); 0 = not fetched |
| `FT_CLOUDS_ENABLED` | 0 | Default for the cloud layer (changeable in the ⚙ menu) |
| `FT_GEOCODE_ENABLED` | 1 | Place search in the settings (OpenStreetMap Nominatim); 0 = off |
| `FT_SATELLITE_ENABLED` | 1 | EUMETSAT satellite images; 0 = no cloud layer and no live satellite map, and the server does not fetch them |
| `FT_WEATHER_POLL_SECONDS` | 600 | Weather refresh interval |
| `FT_MAP_LAYERS` | all | Maps offered in the UI, comma-separated, in this order (see below) |
| `FT_MAP_DEFAULT` | the first in the list (`dark`) | The default map |
| `FT_TILE_URL` | empty | Your own tile source (`{z}`, `{x}`, `{y}`); added first as `custom` and becomes the default |
| `FT_TILE_NAME`, `FT_TILE_ATTRIBUTION` | | Name and attribution of your own map |
| `FT_TILE_FILTER` | empty | `darken` = show your own (light) map darkened |
| `FT_TILE_NO_SEED` | 0 | 1 = `seed-tiles` may not pre-download your own map |
| `FT_TILE_MAX_ZOOM` | 13 | Maximum zoom |
| `FT_TILE_CACHE_DIR` | `data/tiles` | Map tile cache |
| `FT_CACHE_DIR` | `data/cache` | Aircraft, route and photo cache |
| `FT_SETTINGS_FILE` | `data/settings.json` | Where the settings saved in the ⚙ menu go |
| `FT_SETTINGS_EDITABLE` | 1 | 0 = the server-side settings cannot be changed from the UI (only the appearance settings stay in the ⚙ menu) |
| `FT_BRIGHTNESS_ENABLED` | 0 | Brightness control in the UI (☀ button). Only useful on Linux when the server runs on the machine whose display it controls (`/sys/class/backlight`, with write access) |
| `FT_BACKLIGHT_DIR` | `/sys/class/backlight` | Location of the backlight controller |
| `FT_MIN_BRIGHTNESS` | 5 | The UI does not go darker than this |
| `FT_BRIGHTNESS_FILE` | data/brightness.json | Automatic brightness settings (on/off, day and night level). In the ☀ dialog, **Automatic** follows the sun at the map centre: the night level when the sun is more than 6° below the horizon, the day level above 10°, a smooth change in between. A manual change holds until the sun moves the target on |
| `FT_ADSBDB_URL`, `FT_OPENMETEO_URL`, `FT_METAR_URL`, `FT_RAINVIEWER_URL`, `FT_GEOCODE_URL` | the public URLs | Advanced: your own instance or a test mock |

## Satellite images (EUMETSAT)

The images come from the new European weather satellite (MTG) through EUMETSAT's public service, with no API key. There is a new image every 10 minutes, about 30 minutes behind real time, at a resolution of about 1–2 km.

Every 5 minutes the server checks for a newer image, then downloads and caches the tiles in `FT_TILE_CACHE_DIR/sat-*`. Only the last two times are kept. The browser always gets the tiles from the local server.

- **Cloud layer** (⚙ → Clouds):
  - The server turns the infrared image into translucent white clouds. They sit above any map and below the rain radar.
  - It works day and night.
  - It shows high, thick cloud (fronts, thunderstorms) well. Low fog and stratus are almost as warm as the ground (and as grey as snowy mountains) in infrared, so in daytime the server also uses the Cloud Type RGB image, where water cloud and snow look different. Small specks (sunlit snowfields) are filtered out. From zoom 8 the edges of daytime cloud come from the 0.5 km visible channel, so they stay sharp at the default zoom. At night the server fetches only the infrared image.
  - At night only the infrared image counts, so low cloud is missing. At dusk, with a very low sun, the daytime part fades.
- **Live satellite** map:
  - A true-colour image (GeoColour). In daytime it shows every cloud, fog included.
  - It gets blurry when you zoom in far.

Lite mode shows neither.

**Coverage:** the MTG satellite stands over 0° longitude, so the images cover Europe, Africa, the Middle East and the Atlantic. When the centre of the area is farther away (e.g. South-East Asia or the Americas), the cloud layer switch and the live satellite map are not offered, and the server does not fetch satellite images.

**Why the radar can show rain where the cloud layer is empty:**

- At night the cloud layer comes from the infrared image alone, which only shows cold (high or thick) cloud tops. A lot of rain falls from low, relatively warm layer clouds (stratus, nimbostratus) that look almost like the ground in infrared.
- The satellite image is about 30 minutes behind, the radar about 10.
- The radar also shows very weak returns (the beige edge of the colour bar), which are often drizzle or rain that evaporates before reaching the ground.

## Maps

Switch maps in ⚙ Settings. The browser remembers the choice, so each device can use a different map. A new device starts with `FT_MAP_DEFAULT`.

| ID | Name | Source | Labels | Pre-downloadable |
|---|---|---|---|---|
| `dark` | Dark | Esri World Dark Gray | Esri Dark Gray Reference | yes |
| `dark-plain` | Dark, no labels | Esri World Dark Gray | – | yes |
| `satellite` | Satellite | Esri World Imagery | Esri Boundaries and Places | yes |
| `live-sat` | Live satellite (EUMETSAT) | EUMETSAT MTG GeoColour, refreshed every 10 minutes | Esri Boundaries and Places | **no** |
| `osm-dark` | OpenStreetMap, darkened | OSM + CSS filter | (in the map) | **no** |
| `topo` | Topographic | OpenTopoMap | (in the map) | **no** |
| `esri-topo` | Esri topographic | Esri World Topo Map | (in the map) | yes |
| `osm` | OpenStreetMap | OSM | (in the map) | **no** |
| `light` | Light | Esri World Light Gray | Esri Light Gray Reference | yes |

The label layer is a separate transparent tile layer between the map and the aircraft, so place names stay readable above the radar.

> OpenStreetMap and OpenTopoMap are run by volunteers. They allow normal browsing but forbid bulk downloads, so `seed-tiles` refuses them.

## Data sources

| Source | For | Key | Notes |
|---|---|---|---|
| adsb.fi opendata | aircraft | not needed | max. 250 NM |
| adsb.lol | aircraft (fallback) | not needed | same format |
| Open-Meteo | weather | not needed | |
| OpenStreetMap Nominatim | place search in the settings | not needed | max. 1 request/s and no search-as-you-type: the UI searches on Enter or the button, the server spaces out and caches requests |
| aviationweather.gov | METAR | not needed | |
| RainViewer | rain radar | not needed | free tier: max. zoom 7, attribution required |
| EUMETSAT EUMETView | cloud layer, live satellite | not needed | no fee or access restriction, with "© EUMETSAT" attribution |
| Esri (ArcGIS Online) | maps, labels | not needed | with attribution; CARTO basemaps require an API key since 2026 |
| OpenStreetMap, OpenTopoMap | maps | not needed | with attribution; bulk download forbidden |
| adsbdb.com | type, registration, route, photo URL | not needed | |
| airport-data.com | photo | not needed | the UI shows "Photo: airport-data.com" |

> The route (origin and destination) **does not come from the aircraft**. A community database assigns it to the callsign. For scheduled flights it is usually right, but it can be stale or missing. The UI therefore checks it against the aircraft's position and track:
>
> - If the aircraft is far from the great circle between the two airports, or is not between them, the route belongs to another flight and is not shown. Correct routes measured within about 2%; the limit is 150 km or 10% of the route length, whichever is larger.
> - Many airlines use the same callsign in both directions. If the aircraft is clearly flying towards the origin and away from the destination, the route is shown reversed. Within about 40 km of either airport the direction is ignored.
>
> Airports are shown with their country's ISO code, e.g. "Munich (DE)".

## Translations

All UI text is in `web/static/i18n.js`, one dictionary per language (`en`, `de`, `hu`). A key missing from a language falls back to English. To add a language:

1. Add a dictionary to `i18n.js`.
2. Add its locale to `LANGS` at the top of `app.js`.

Server log messages are in Hungarian.

## Files

```
main.go          entry point: serve | seed-tiles | version, -config flag
config.go        configuration (environment variables + env file)
settings.go      settings editable from the UI (centre, radius, METAR, rotation, radar, clouds) and their storage
geocode.go       place search (Nominatim): spacing, cache
metar.go         METAR: fetching, decoding, nearest station (AUTO), list of nearby stations
geo.go           distance, tile coordinates
httpclient.go    HTTP client with User-Agent, error codes
store.go         atomic file writes
adsb.go          ADS-B fetching, normalisation, trails
weather.go       Open-Meteo, METAR, RainViewer
satellite.go     EUMETSAT satellite images: latest time, tile proxy, infrared → translucent clouds
lookup.go        adsbdb: type, route, photo + cache
layers.go        built-in maps, FT_MAP_LAYERS / FT_TILE_URL parsing
tiles.go         map tile proxy per layer + seeding
brightness.go    backlight and automatic brightness (optional)
app.go           HTTP routes, template, embedded files
airspace_test.go tests
web/             UI (index.html, app.css, app.js, i18n.js = translations, Leaflet)
scripts/         build.sh, dev.sh, fetch-vendor.sh
```

The frontend (`web/static/app.js`) depends on the backend's JSON format. If you rename an API field, change both sides.

## License

[MIT](LICENSE). The license covers this code only. The data sources and map tiles (adsb.fi, adsb.lol, Open-Meteo, aviationweather.gov, RainViewer, EUMETSAT, OpenStreetMap, Esri and the others under [Data sources](#data-sources) and [Maps](#maps)) keep their own terms, which apply to whoever runs the server. The bundled Leaflet is BSD-2-Clause.
