# Légtér (airspace)

[English](README.md) · **Magyar**

Repülőkövető kijelző böngészőben: térkép a környéken repülő gépekkel (élő ADS-B adatok), nyomvonallal, magasság szerinti színezéssel, időjárással, METAR-ral és esőradarral. Egy kártya váltakozva mutatja a gépek adatait (fotó, típus, honnan–hová), koppintásra egy gépen marad. A felület angolul, németül vagy magyarul, metrikus, angolszász (imperial) vagy repülős mértékegységekkel használható.

A backend **egyetlen Go bináris** (csak standard könyvtár, kb. 9 MB, futás közben kb. 15 MB RAM). Bármilyen gépen futtatható (Mac, Linux, Raspberry Pi, régi tablet), a felület bármilyen böngészőből megnyitható: laptopról, telefonról vagy kioszk módban futó kijelzőről. Az elrendezés igazodik a képernyő méretéhez és tájolásához.

```
airspace (egy Go folyamat)
 ├─ goroutine: ADS-B lekérés 5 mp-enként ──► adsb.fi / adsb.lol / saját readsb
 ├─ goroutine: időjárás 10 percenként ─────► Open-Meteo, METAR, RainViewer
 ├─ goroutine: műholdkép-időpont 5 percenként ► EUMETSAT
 └─ HTTP (FT_LISTEN)
      ├─ /                     felület (beágyazott HTML/JS/CSS + Leaflet)
      ├─ /api/aircraft.json    gépek + nyomvonal (memóriából)
      ├─ /api/weather.json     időjárás, METAR, radar- és műholdkép-időpont (memóriából)
      ├─ /api/metar-stations   közeli jelentő METAR állomások (a beállításokhoz)
      ├─ /api/geocode          helykeresés: város vagy cím → koordináta ──► OpenStreetMap Nominatim
      ├─ /api/details/<hex>    típus, útvonal ──► adsbdb.com   (lemez-cache)
      ├─ /api/photo/<hex>.jpg  fotó-proxy ──────► airport-data.com (lemez-cache)
      ├─ /api/settings         ⚙ beállítások (GET / POST / DELETE; mentés: FT_SETTINGS_FILE)
      ├─ /api/brightness       fényerő (csak ha FT_BRIGHTNESS_ENABLED=1)
      ├─ /sat/<termék>/<idő>/z/x/y  műholdcsempe-proxy ► EUMETSAT (lemez-cache)
      └─ /tiles/<térkép>/z/x/y.png  térkép-proxy ► Esri / OSM / OpenTopoMap (lemez-cache, térképenként)
```

## Gyors indítás

Go 1.22 vagy újabb kell hozzá (`brew install go`).

```bash
./scripts/fetch-vendor.sh      # Leaflet letöltése (a repóban már benne van; frissítéshez)
go vet ./... && go test ./...  # tesztek (hálózat nélkül, mock szerverekkel)
cp .env.example .env           # a középpontot itt vagy indulás után a ⚙ menüben adhatod meg
./scripts/dev.sh               # = go run . serve
```

Nyisd meg: <http://127.0.0.1:8000/>.

A frontend fájljai fordításkor kerülnek a binárisba, ezért ha az `app.js`-t, az `i18n.js`-t vagy a CSS-t módosítod, a szervert újra kell indítani.

### Fordítás más eszközre

```bash
./scripts/build.sh                                      # a saját gépre → dist/airspace
GOOS=linux GOARCH=arm64 ./scripts/build.sh              # pl. Raspberry Pi 4/5
GOOS=linux GOARCH=amd64 GOAMD64=v1 ./scripts/build.sh   # régi x86 tablet (Atom, nincs AVX)
```

Futtatás:

```bash
airspace -config /útvonal/airspace.env serve   # vagy: FT_CONFIG_FILE=… airspace serve
airspace seed-tiles -max-zoom 11               # a környék térképének előtöltése (offline működéshez)
airspace seed-tiles -layer satellite           # egy másik térkép előtöltése (a felirat-rétegével együtt)
airspace version
```

Ha nincs `-config` kapcsoló és `FT_CONFIG_FILE` sem, a munkakönyvtár `.env` fájlját olvassa (ha van). A környezeti változók mindig felülírják a fájl értékeit.

## Beállítások

**A figyelt terület közepe** a `.env`-ben adható meg (`FT_CENTER_LAT`, `FT_CENTER_LON`); a `.env.example` Budapest belvárosával indul. Ha ott üres, a felület induláskor a ⚙ Beállítások ablakával kéri be. Addig a szerver nem kér le adatot.

### ⚙ Beállítások menü

A térkép bal felső sarkában lévő ⚙ gombbal a felületről is állítható.

**Megjelenés** (a böngésző jegyzi meg, így eszközönként más lehet):

- az **elrendezés**:
  - *Oldalpanel*: óra, időjárás, a kiemelt gép adatlapja és a közeli gépek listája a térkép mellett. A térkép panel felőli szélén lévő nyíllal a panel bezárható (bezárva a nyíl megfordul). Ilyenkor a térkép teljes szélességű, a gépváltás, az óra és a részletek betöltése szünetel. Egy gépre koppintva a panel újra kinyílik, és azt a gépet mutatja.
  - *Kompakt*: csak a térkép, kis képernyőre. A kiemelt gép mellett szövegbuborék mutatja az üzemeltetőt, a típust, honnan–hová tart, a magasságot és a sebességet. A gépváltás itt is megy, a buborékra koppintva rögzíthető.
- a **térkép** (lásd lent),
- a **nyelv**: angol (alapértelmezett), német vagy magyar,
- a **mértékegységek**:

  | | Magasság | Sebesség, szél | Függőleges | Távolság | Hőmérséklet | Légnyomás | Látás |
  |---|---|---|---|---|---|---|---|
  | Metrikus (alap) | m | km/h | m/s | km | °C | hPa | m / km |
  | Angolszász (imperial) | ft | mph | ft/min | mi | °F | inHg | mi |
  | Repülős | ft | kt | ft/min | NM | °C | hPa | m / km |

  Mindenre vonatkozik: gépadatok, lista, buborék, távolságkörök, időjárás, METAR, és a beállításokban a sugár is a választott egységben adható meg.
- a **Lite mód** gyenge eszközre (például régi tabletre). Bekapcsolva:
  - a térkép rögzítetten a legkönnyebb („Sötét, feliratok nélkül”: egyetlen réteg, szűrő és felirat-réteg nélkül);
  - nincs animáció: a gépváltás, a buborék, a panel be- és kicsúszása és a helikopterrotor is áll, a folyamatosan fogyó csík rejtve;
  - a gépek nem 15-ször rajzolódnak újra másodpercenként, hanem csak annyiszor, hogy a leggyorsabb látható gép kb. 1 képpontot lépjen (szokásos nagyításon 1–2-szer), térképmozgatáskor és új adatnál azonnal;
  - ritkább frissítés: a gépek 10, az időjárás 5 percenként, az óra és az állapotsor 5 másodpercenként frissül.

  A váltáskor az oldal újratölt (ahogy a nyelv és a mértékegység váltásakor is). Normál módban a rajzolás 15 kép/s, de a böngésző csak akkor ébred, amikor rajzolni kell.

**Figyelt terület, időjárás és váltás** (a szerveren tárolódik, minden megnyitott felületre érvényes):

- a figyelt terület **középpontja** (város vagy cím alapján keresve – egy találatnál rögtön kitölti, többnél listából választható –, beírva, egyben bemásolva, például `47.4979, 19.0402`, a térkép aktuális közepéből, vagy a böngésző helymeghatározásából; ez utóbbi csak `localhost`-on vagy HTTPS-en működik),
- a **sugár**,
- a **METAR állomás** (lásd lent),
- a kiemelt gép **váltási ideje**,
- az **esőradar** be- és kikapcsolása. A radarcsíkok csak ott látszanak, ahol éppen esik. A bal alsó sarokban jelmagyarázat mutatja a színeket (gyenge, mérsékelt, erős, extrém; a hó világoskék). A RainViewer ingyenes csempéi csak egy színsémával érhetők el, ezért a radar áttetszően jelenik meg, hogy a térkép olvasható maradjon.
- a **felhőréteg** be- és kikapcsolása (lásd lent, „Műholdképek”).

A mentett értékek a szerveren tárolódnak (`FT_SETTINGS_FILE`, alapból `data/settings.json`), és felülírják a `.env` értékeit; újraindítás után is megmaradnak. Mentés után minden megnyitott felület (például a tablet is) magától újratöltődik az új beállításokkal. A **Visszaállítás (.env)** gomb törli a mentett fájlt.

Nyilvános helyen lévő kijelzőn az `FT_SETTINGS_EDITABLE=0` elrejti a szerveren tárolt beállításokat (a megjelenés továbbra is választható), és a szerver is elutasítja a módosítást.

### METAR

A METAR a repülőterek szabványos időjárás-jelentése (általában fél- vagy egyóránként): szél, látás, felhőalap, hőmérséklet, légnyomás. Valódi reptéri mérés, szemben a fölötte látható modell-időjárással. A panelen az állomás és a jelentés ideje mellett rövid összefoglaló jelenik meg a felület nyelvén és mértékegységeivel (pl. „változó szél 2 km/h · látás 10 km+ · felhőtlen · 1 °C (harmatpont −5 °C) · 1032 hPa”), alatta kicsiben a nyers kód. A színes címke a repülési kategória (VFR, MVFR, IFR, LIFR), rámutatva magyarázattal.

A ⚙ menüben listából választható: **Automatikus** (a figyelt terület közepéhez legközelebbi, éppen jelentő állomás; helyszínváltáskor magától követi), a közeli jelentő állomások névvel és távolsággal (a középpont megadásakor frissül), egy tetszőleges ICAO-kód, vagy „Nincs METAR”.

### Gépikonok

Az ikon a gép fajtáját mutatja: utasszállító, nagy (széles törzsű) gép, kisgép, helikopter (forgó rotorral), vitorlázó, ballon, drón és földi jármű. A fajta az ADS-B kategóriából jön, ha az hiányzik, a típuskódból. A szín a magasságot jelzi.

| Változó | Alapérték | Leírás |
|---|---|---|
| `FT_CENTER_LAT`, `FT_CENTER_LON` | nincs (a `.env.example`-ben Budapest) | A figyelt terület közepe (tizedesfok, ponttal). Üresen a ⚙ menüben kell megadni |
| `FT_LISTEN` | `127.0.0.1:8000` | Hol figyeljen. `0.0.0.0:8000` = a helyi hálózat más eszközeiről is elérhető |
| `FT_RADIUS_KM` | 75 | Sugár km-ben (max. kb. 460) |
| `FT_MAP_ZOOM` | automatikus | Alap nagyítás (0,5-ös lépés is lehet). Üresen vagy 0-val a figyelt kör kitölti a térképet, bármekkora a képernyő |
| `FT_METAR_STATION` | `AUTO` | `AUTO` = a legközelebbi jelentő állomás, vagy ICAO-kód (pl. `LHBP`, `LOWW`), `NONE` = nincs METAR |
| `FT_IDLE_RECENTER_SECONDS` | 90 | Ennyi mp tétlenség után visszaáll az alapnézetre (0 = soha) |
| `FT_ADSB_URL` | adsb.fi | `{lat}`, `{lon}`, `{dist}` helyettesítőkkel; saját readsb/tar1090 `aircraft.json` is lehet |
| `FT_AIRCRAFT_POLL_SECONDS` | 5 | Repülőadat lekérési gyakorisága |
| `FT_TRAIL_POINTS` | 48 | Nyomvonal hossza (pontok) |
| `FT_LIST_SIZE` | 0 | Hány gép legyen a listában; 0 = mind (a lista görgethető) |
| `FT_ROTATE_SECONDS` | 15 | Ennyi mp-enként vált a kiemelt gép (3–600) |
| `FT_HOLD_SECONDS` | 45 | Koppintás után ennyi mp-ig marad a kiválasztott gépen |
| `FT_ROTATE_SKIP_GROUND` | 1 | A földön álló gépeket kihagyja a váltásból |
| `FT_LOOKUP_ENABLED` | 1 | Típus, fotó, útvonal lekérése (adsbdb.com) |
| `FT_RADAR_ENABLED` | 1 | RainViewer radar alapértéke (a ⚙ menüben átállítható); 0 = nem kéri le |
| `FT_CLOUDS_ENABLED` | 0 | Felhőréteg alapértéke (a ⚙ menüben átállítható) |
| `FT_GEOCODE_ENABLED` | 1 | Helykeresés a beállításokban (OpenStreetMap Nominatim); 0 = kikapcsolva |
| `FT_SATELLITE_ENABLED` | 1 | EUMETSAT műholdképek; 0 = nincs felhőréteg és élő műholdkép térkép, a szerver nem is kéri le |
| `FT_WEATHER_POLL_SECONDS` | 600 | Időjárás frissítése |
| `FT_MAP_LAYERS` | mind | A felületen kínált térképek, vesszővel, ebben a sorrendben (lásd lent) |
| `FT_MAP_DEFAULT` | a lista első eleme (`dark`) | Az alapértelmezett térkép |
| `FT_TILE_URL` | üres | Saját térképforrás (`{z}`, `{x}`, `{y}`); `custom` néven a lista elejére kerül, és ez lesz az alapértelmezett |
| `FT_TILE_NAME`, `FT_TILE_ATTRIBUTION` | | A saját térkép neve és forrásmegjelölése |
| `FT_TILE_FILTER` | üres | `darken` = a saját (világos) térképet a felület sötétítve mutatja |
| `FT_TILE_NO_SEED` | 0 | 1 = a saját térképet a `seed-tiles` nem töltheti elő |
| `FT_TILE_MAX_ZOOM` | 13 | Max. nagyítás |
| `FT_TILE_CACHE_DIR` | `data/tiles` | Térkép-cache |
| `FT_CACHE_DIR` | `data/cache` | Gép-, útvonal- és fotó-cache |
| `FT_SETTINGS_FILE` | `data/settings.json` | A ⚙ menüben mentett beállítások helye |
| `FT_SETTINGS_EDITABLE` | 1 | 0 = a szerveren tárolt beállítások a felületről nem módosíthatók (a ⚙ menüben csak az eszköz-beállítások maradnak) |
| `FT_BRIGHTNESS_ENABLED` | 0 | Fényerő-állítás a felületről (☀ gomb). Csak Linuxon van értelme, ha a szerver ugyanazon a gépen fut, amelyiknek a kijelzőjét vezérli (`/sys/class/backlight`, írási joggal) |
| `FT_BACKLIGHT_DIR` | `/sys/class/backlight` | A háttérvilágítás vezérlőjének helye |
| `FT_MIN_BRIGHTNESS` | 5 | Ennél sötétebbre nem engedi a felület |
| `FT_BRIGHTNESS_FILE` | data/brightness.json | Az automatikus fényerő beállításai (be/ki, nappali és éjszakai érték). A ☀ ablakban az **Automatikus** a térkép közepén mért napálláshoz igazodik: ha a Nap 6°-nál mélyebben van a látóhatár alatt, az éjszakai értéket, 10° fölött a nappalit állítja be, a kettő között fokozatosan vált. A kézi állítás addig marad meg, amíg a napállás tovább nem viszi a célértéket |
| `FT_ADSBDB_URL`, `FT_OPENMETEO_URL`, `FT_METAR_URL`, `FT_RAINVIEWER_URL`, `FT_GEOCODE_URL` | a nyilvános címek | Haladó: saját példány vagy teszt mock |

## Műholdképek (EUMETSAT)

Az új európai meteorológiai műhold (MTG) képei az EUMETSAT nyilvános szolgáltatásából jönnek, API-kulcs nélkül. 10 percenként van új kép, kb. 30 perces késéssel, kb. 1–2 km-es felbontásban. A szerver 5 percenként megnézi, van-e újabb, a csempéket letölti és eltárolja (`FT_TILE_CACHE_DIR/sat-*`, csak a legutóbbi két időpontét). A böngésző így mindig a helyi szervertől kéri őket.

- **Felhőréteg** (⚙ → Felhők): az infravörös képből a szerver áttetsző fehér felhőket készít, így bármelyik térkép fölé rakható, az esőradar alá. Éjjel-nappal működik. A magas, vastag felhőzetet (frontok, zivatarok) jól mutatja. Az alacsony köd és rétegfelhő az infravörösön majdnem olyan meleg, mint a talaj (és ugyanolyan szürke, mint a havas hegyek), ezért nappal a szerver a felhőtípus-képet (Cloud Type RGB) is felhasználja, amin a vízfelhő és a hó különbözik. Az apró foltokat (napsütötte hómezők) kiszűri. A 8-as nagyítástól a nappali felhők szélét a 0,5 km-es látható csatorna rajzolja meg, így az alapértelmezett nagyításon is élesek. Éjjel a szerver csak az infravörös képet tölti le. Éjjel csak az infravörös számít, ilyenkor az alacsony felhő hiányzik; alkonyatkor, nagyon alacsony napállásnál a nappali rész elhalványul.
- **Élő műholdkép** térkép: valódi színes kép (GeoColour), amin nappal minden felhő látszik, a köd is. Erősen belenagyítva elmosódik.

Lite módban egyik sem jelenik meg.

**Lefedettség:** az MTG műhold a 0. hosszúsági fok fölött áll, így a képei Európát, Afrikát, a Közel-Keletet és az Atlanti-óceánt fedik le. Ha a figyelt terület közepe ennél messzebb van (pl. Délkelet-Ázsiában vagy Amerikában), a felhőréteg kapcsolója és az élő műholdkép térkép nem jelenik meg, és a szerver nem is kér le műholdképet.

**Miért mutathat esőt a radar ott, ahol a felhőréteg üres:**

- Éjjel a felhőréteg csak az infravörös képből készül, ami csak a hideg (magas vagy vastag) felhőtetőket mutatja. Sok eső alacsony, viszonylag meleg rétegfelhőből (stratus, nimbostratus) hullik, ami az infravörösön majdnem olyan, mint a talaj.
- A műholdkép kb. 30, a radar kb. 10 perc késésben van.
- A radar a nagyon gyenge visszaverődést is mutatja (a színsáv bézs eleje), ami gyakran szitálás, vagy földet sem érő, elpárolgó csapadék.

## Térképek

A ⚙ Beállításokban lehet váltani. A választást a böngésző megjegyzi, így eszközönként más térkép is lehet; új eszközön az `FT_MAP_DEFAULT` az alapértelmezett.

| Azonosító | Név | Forrás | Feliratok | Előtölthető |
|---|---|---|---|---|
| `dark` | Sötét | Esri World Dark Gray | Esri Dark Gray Reference | igen |
| `dark-plain` | Sötét, feliratok nélkül | Esri World Dark Gray | – | igen |
| `satellite` | Műhold | Esri World Imagery | Esri Boundaries and Places | igen |
| `live-sat` | Élő műholdkép (EUMETSAT) | EUMETSAT MTG GeoColour, 10 percenként frissül | Esri Boundaries and Places | **nem** |
| `osm-dark` | OpenStreetMap, sötétítve | OSM + CSS szűrő | (a térképen) | **nem** |
| `topo` | Domborzat | OpenTopoMap | (a térképen) | **nem** |
| `esri-topo` | Esri topo | Esri World Topo Map | (a térképen) | igen |
| `osm` | OpenStreetMap | OSM | (a térképen) | **nem** |
| `light` | Világos | Esri World Light Gray | Esri Light Gray Reference | igen |

A felirat-réteg külön átlátszó csempe a térkép és a repülők között, így a településnevek a radar fölött is olvashatók.

> Az OpenStreetMap és az OpenTopoMap önkéntesen üzemeltetett szerverek: normál böngészést engednek, de a tömeges előtöltést tiltják, ezért ezeknél a `seed-tiles` hibát ad.

## Adatforrások

| Forrás | Mire | Kulcs | Megjegyzés |
|---|---|---|---|
| adsb.fi opendata | repülők | nem kell | max. 250 NM |
| adsb.lol | repülők (tartalék) | nem kell | ugyanilyen formátum |
| Open-Meteo | időjárás | nem kell | |
| OpenStreetMap Nominatim | helykeresés a beállításokban | nem kell | max. 1 kérés/mp, gépelés közbeni keresés nélkül: a felület Enterre vagy gombra keres, a szerver ütemez és gyorsítótáraz |
| aviationweather.gov | METAR | nem kell | |
| RainViewer | esőradar | nem kell | free tier: max. zoom 7, attribúció kötelező |
| EUMETSAT EUMETView | felhőréteg, élő műholdkép | nem kell | díj és hozzáférési korlátozás nélkül, „© EUMETSAT” forrásmegjelöléssel |
| Esri (ArcGIS Online) | térképek, feliratok | nem kell | attribúcióval; a CARTO basemaps 2026 óta API-kulcsot kér |
| OpenStreetMap, OpenTopoMap | térképek | nem kell | attribúcióval; tömeges letöltés tilos |
| adsbdb.com | típus, lajstrom, útvonal, fotó-URL | nem kell | |
| airport-data.com | fotó | nem kell | a felületen „Fotó: airport-data.com” felirat jelenik meg |

> Az útvonal (honnan–hová) **nem a géptől jön**: egy közösségi adatbázis rendeli hozzá a hívójelhez. Menetrendszerű járatoknál általában jó, de lehet elavult vagy hiányzó. Ezért a felület összeveti a gép helyzetével és irányával:
>
> - Ha a gép messze van a két reptér közti főkörtől, vagy nem a kettő között jár, az útvonal egy másik járaté, és nem jelenik meg. A jó útvonalak a mérések szerint kb. 2%-on belül vannak; a határ 150 km vagy az útvonal hosszának 10%-a, amelyik nagyobb.
> - Sok légitársaság oda-vissza ugyanazt a hívójelet használja. Ha a gép egyértelműen az indulási reptér felé repül és a céltól távolodik, az útvonal fordítva jelenik meg. Bármelyik reptértől kb. 40 km-en belül az irányt nem veszi figyelembe.
>
> A repterek mellett zárójelben az ország ISO-kódja áll, pl. „Munich (DE)”.

## Fájlok

```
main.go          belépési pont: serve | seed-tiles | version, -config kapcsoló
config.go        beállítások (környezeti változók + env fájl)
settings.go      a felületről módosítható beállítások (középpont, sugár, METAR, váltás, radar, felhők) és mentésük
geocode.go       helykeresés (Nominatim): ütemezés, cache
metar.go         METAR: lekérés, kibontás, legközelebbi állomás (AUTO), közeli állomások listája
geo.go           távolság, csempe-koordináták
httpclient.go    HTTP kliens User-Agenttel, hibakódok
store.go         atomikus fájlírás
adsb.go          ADS-B lekérés, normalizálás, nyomvonal
weather.go       Open-Meteo, METAR, RainViewer
satellite.go     EUMETSAT műholdképek: legfrissebb időpont, csempe-proxy, infravörös → áttetsző felhők
lookup.go        adsbdb: típus, útvonal, fotó + cache
layers.go        beépített térképek, FT_MAP_LAYERS / FT_TILE_URL feldolgozása
tiles.go         térképcsempe-proxy rétegenként + seed
brightness.go    háttérvilágítás és automatikus fényerő (opcionális)
app.go           HTTP útvonalak, sablon, beágyazott fájlok
airspace_test.go tesztek
web/             felület (index.html, app.css, app.js, i18n.js = fordítások, Leaflet)
scripts/         build.sh, dev.sh, fetch-vendor.sh
```

A frontend (`web/static/app.js`) a backend JSON-formátumára épül: ha egy API-mezőt átnevezel, mindkét oldalon módosítani kell.

## Licenc

[MIT](LICENSE). A licenc csak erre a kódra vonatkozik. Az adatforrásoknak és a térképcsempéknek (adsb.fi, adsb.lol, Open-Meteo, aviationweather.gov, RainViewer, EUMETSAT, OpenStreetMap, Esri és a többi, lásd [Adatforrások](#adatforrások) és [Térképek](#térképek)) saját felhasználási feltételeik vannak, ezek arra vonatkoznak, aki a szervert futtatja. A beépített Leaflet BSD-2-Clause licencű.
