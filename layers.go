package main

import (
	"fmt"
	"strings"
)

// TileLayer – egy térképforrás. A felület a választható (nem Overlay) rétegek közül kínál; az Overlay rétegek
// átlátszó felirat-rétegek, amelyeket egy alaptérkép a Labels mezőjével kapcsol be maga fölé.
type TileLayer struct {
	ID          string
	Name        string
	URL         string // {z}, {x}, {y} (és {s}) helyettesítőkkel
	Attribution string
	MaxZoom     int    // a forrás legnagyobb natív nagyítása (0 = nincs külön korlát); fölötte felskálázunk
	Labels      string // a fölé rakott felirat-réteg azonosítója (üres = nincs)
	Filter      string // CSS szűrő a felületen: "" vagy "darken" (világos térkép sötétítése)
	NoSeed      bool   // a szolgáltató szabályzata tiltja a tömeges előtöltést (seed-tiles)
	Overlay     bool   // csak felirat-réteg, önmagában nem választható
	Live        string // időben változó műholdkép (satellite.go termék, pl. "geocolour"); a /sat proxyn jön
}

const attrEumetsat = `&copy; <a href="https://www.eumetsat.int/">EUMETSAT</a>`

const esriBase = "https://server.arcgisonline.com/ArcGIS/rest/services/"

const (
	attrEsri = `Tiles &copy; <a href="https://www.esri.com/">Esri</a>`
	attrOSM  = `&copy; <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a>`
)

// builtinLayers – kulcs nélkül használható térképek. A sorrend a felület választólistájának sorrendje.
var builtinLayers = []TileLayer{
	{ID: "dark", Name: "Sötét", URL: esriBase + "Canvas/World_Dark_Gray_Base/MapServer/tile/{z}/{y}/{x}",
		Attribution: attrEsri + " &mdash; Esri, HERE, Garmin, " + attrOSM, MaxZoom: 16, Labels: "dark-labels"},
	{ID: "dark-plain", Name: "Sötét, feliratok nélkül", URL: esriBase + "Canvas/World_Dark_Gray_Base/MapServer/tile/{z}/{y}/{x}",
		Attribution: attrEsri + " &mdash; Esri, HERE, Garmin, " + attrOSM, MaxZoom: 16},
	{ID: "satellite", Name: "Műhold", URL: esriBase + "World_Imagery/MapServer/tile/{z}/{y}/{x}",
		Attribution: attrEsri + " &mdash; Esri, Maxar, Earthstar Geographics", MaxZoom: 18, Labels: "places"},
	{ID: "live-sat", Name: "Élő műholdkép (EUMETSAT)", Attribution: attrEumetsat, MaxZoom: 7,
		Labels: "places", NoSeed: true, Live: "geocolour"},
	{ID: "osm-dark", Name: "OpenStreetMap, sötétítve", URL: "https://tile.openstreetmap.org/{z}/{x}/{y}.png",
		Attribution: attrOSM, MaxZoom: 19, Filter: "darken", NoSeed: true},
	{ID: "topo", Name: "Domborzat (OpenTopoMap)", URL: "https://tile.opentopomap.org/{z}/{x}/{y}.png",
		Attribution: attrOSM + `, SRTM | &copy; <a href="https://opentopomap.org">OpenTopoMap</a> (CC-BY-SA)`,
		MaxZoom:     17, NoSeed: true},
	{ID: "esri-topo", Name: "Esri topo", URL: esriBase + "World_Topo_Map/MapServer/tile/{z}/{y}/{x}",
		Attribution: attrEsri + " &mdash; Esri, HERE, Garmin, " + attrOSM, MaxZoom: 18},
	{ID: "osm", Name: "OpenStreetMap", URL: "https://tile.openstreetmap.org/{z}/{x}/{y}.png",
		Attribution: attrOSM, MaxZoom: 19, NoSeed: true},
	{ID: "light", Name: "Világos", URL: esriBase + "Canvas/World_Light_Gray_Base/MapServer/tile/{z}/{y}/{x}",
		Attribution: attrEsri + " &mdash; Esri, HERE, Garmin, " + attrOSM, MaxZoom: 16, Labels: "light-labels"},

	// Felirat-rétegek (átlátszó PNG)
	{ID: "dark-labels", URL: esriBase + "Canvas/World_Dark_Gray_Reference/MapServer/tile/{z}/{y}/{x}", MaxZoom: 16, Overlay: true},
	{ID: "light-labels", URL: esriBase + "Canvas/World_Light_Gray_Reference/MapServer/tile/{z}/{y}/{x}", MaxZoom: 16, Overlay: true},
	{ID: "places", URL: esriBase + "Reference/World_Boundaries_and_Places/MapServer/tile/{z}/{y}/{x}", MaxZoom: 18, Overlay: true},
}

// buildLayers – a felületen kínált térképek összeállítása a beállításokból.
//
//	FT_MAP_LAYERS   vesszővel elválasztott azonosítók (üres = mind), ebben a sorrendben jelennek meg
//	FT_MAP_DEFAULT  az alapértelmezett térkép (üres = a lista első eleme)
//	FT_TILE_URL     saját forrás: "custom" azonosítóval a lista elejére kerül, és ez lesz az alapértelmezett
func buildLayers(p *envParser) (layers []TileLayer, def string) {
	byID := map[string]TileLayer{}
	var selectable []string
	for _, l := range builtinLayers {
		byID[l.ID] = l
		if !l.Overlay {
			selectable = append(selectable, l.ID)
		}
	}

	wanted := selectable
	if v := p.str("FT_MAP_LAYERS", ""); v != "" {
		wanted = nil
		for _, id := range strings.Split(v, ",") {
			id = strings.TrimSpace(id)
			if l, ok := byID[id]; !ok || l.Overlay {
				p.errs = append(p.errs, fmt.Sprintf("FT_MAP_LAYERS: ismeretlen térkép %q (lehetséges: %s)", id, strings.Join(selectable, ", ")))
				continue
			}
			wanted = append(wanted, id)
		}
	}

	if u := p.str("FT_TILE_URL", ""); u != "" {
		custom := TileLayer{ID: "custom", Name: p.str("FT_TILE_NAME", "Saját térkép"), URL: u,
			Attribution: p.str("FT_TILE_ATTRIBUTION", ""), NoSeed: p.bool("FT_TILE_NO_SEED", false),
			Filter: p.str("FT_TILE_FILTER", "")}
		if custom.Filter != "" && custom.Filter != "darken" {
			p.errs = append(p.errs, "FT_TILE_FILTER: csak üres vagy \"darken\" lehet")
		}
		layers = append(layers, custom)
		def = "custom"
	}
	satOn := p.bool("FT_SATELLITE_ENABLED", true)
	seen := map[string]bool{}
	for _, id := range wanted {
		if seen[id] {
			continue
		}
		seen[id] = true
		l := byID[id]
		if l.Live != "" && !satOn {
			continue // műholdképek kikapcsolva: az élő műholdkép sem kínálható
		}
		layers = append(layers, l)
		if l.Labels != "" && !seen[l.Labels] {
			seen[l.Labels] = true
			layers = append(layers, byID[l.Labels])
		}
	}

	if v := p.str("FT_MAP_DEFAULT", ""); v != "" {
		def = ""
		for _, l := range layers {
			if l.ID == v && !l.Overlay {
				def = v
			}
		}
		if def == "" {
			p.errs = append(p.errs, fmt.Sprintf("FT_MAP_DEFAULT: %q nincs a kínált térképek között", v))
		}
	}
	if def == "" {
		for _, l := range layers {
			if !l.Overlay {
				def = l.ID
				break
			}
		}
	}
	if def == "" {
		p.errs = append(p.errs, "nincs egyetlen térkép sem beállítva (FT_MAP_LAYERS)")
	}
	return layers, def
}
