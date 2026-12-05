/* Légtér – repülőkövető kijelző (bármilyen eszközön, böngészőből) */
(function () {
  "use strict";

  const cfg = JSON.parse(document.getElementById("ft-config").textContent);
  // Nincs alapértelmezett helyszín: ha a szerveren sincs beállítva, a felület a beállításokkal indul.
  const CENTER = cfg.has_center ? L.latLng(cfg.center_lat, cfg.center_lon) : null;

  // Az ADS-B adatok repülős egységekben jönnek (ft, kt, ft/min, NM) – a kijelzés metrikus.
  const FT_TO_M = 0.3048;
  const KT_TO_KMH = 1.852;
  const KT_TO_MS = 0.514444;
  const FPM_TO_MS = 0.00508;
  const NM_TO_KM = 1.852;
  const M_PER_DEG = 111320;

  const MAX_EXTRAPOLATE_S = 30;   // ennél régebbi pozíciót nem görgetünk tovább
  const BLEND_MS = 1500;          // új adatnál ennyi idő alatt simul át a pozíció
  const FRAME_MS = 1000 / 15;     // 15 fps elég, és kíméli a CPU-t
  const STALE_S = 30;
  const RELOAD_MS = 6 * 3600 * 1000; // óvatosságból 6 óránként újratölt (memóriaszivárgás ellen)
  const DETAILS_RETRY_MS = 60 * 1000;
  const EMERGENCY = new Set(["7500", "7600", "7700"]);
  const FLIGHT_CAT_CLASS = { VFR: "vfr", MVFR: "mvfr", IFR: "ifr", LIFR: "lifr" };

  // ---------- segédfüggvények
  const $ = (id) => document.getElementById(id);
  const isNum = (v) => typeof v === "number" && Number.isFinite(v);
  const nf0 = new Intl.NumberFormat("hu-HU", { maximumFractionDigits: 0 });
  const nf1 = new Intl.NumberFormat("hu-HU", { minimumFractionDigits: 1, maximumFractionDigits: 1 });

  function el(tag, cls, text) {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }

  const label = (a) => a.callsign || a.reg || a.hex.toUpperCase();

  function fmtAlt(a) {
    if (a.ground) return "földön";
    if (!isNum(a.alt)) return "–";
    return nf0.format(Math.round((a.alt * FT_TO_M) / 10) * 10) + " m";
  }
  const fmtSpeed = (a) => (isNum(a.gs) ? nf0.format(Math.round(a.gs * KT_TO_KMH)) + " km/h" : "–");
  const fmtDist = (a) => nf1.format(a.dist_nm * NM_TO_KM) + " km";

  function typeText(a, ac) {
    if (ac && (ac.manufacturer || ac.type)) return [ac.manufacturer, ac.type].filter(Boolean).join(" ");
    return a.type || "–";
  }

  function fmtVrate(v) {
    if (!isNum(v)) return "–";
    const ms = v * FPM_TO_MS;
    if (Math.abs(ms) < 0.5) return "vízszintes";
    return (ms > 0 ? "↑ " : "↓ ") + nf1.format(Math.abs(ms)) + " m/s";
  }

  function altColor(a, alpha) {
    const al = alpha == null ? 1 : alpha;
    if (a.ground) return `rgba(150,150,150,${al})`;
    if (!isNum(a.alt)) return `rgba(210,210,210,${al})`;
    const t = Math.min(Math.max(a.alt / 40000, 0), 1);
    const hue = 20 + t * 280; // alacsony: narancs → magas: lila
    return `hsla(${hue.toFixed(0)},85%,58%,${al})`;
  }

  const DIRS = ["É", "ÉÉK", "ÉK", "KÉK", "K", "KDK", "DK", "DDK", "D", "DDNy", "DNy", "NyDNy", "Ny", "NyÉNy", "ÉNy", "ÉÉNy"];
  const dirText = (deg) => (isNum(deg) ? DIRS[Math.round(deg / 22.5) % 16] : "");

  function wmoText(code) {
    if (!isNum(code)) return "–";
    if (code === 0) return "derült";
    if (code === 1) return "többnyire derült";
    if (code === 2) return "részben felhős";
    if (code === 3) return "borult";
    if (code === 45 || code === 48) return "köd";
    if (code >= 51 && code <= 55) return "szitálás";
    if (code === 56 || code === 57) return "ónos szitálás";
    if (code >= 61 && code <= 65) return "eső";
    if (code === 66 || code === 67) return "ónos eső";
    if (code >= 71 && code <= 75) return "havazás";
    if (code === 77) return "hószemcse";
    if (code >= 80 && code <= 82) return "zápor";
    if (code === 85 || code === 86) return "hózápor";
    if (code === 95) return "zivatar";
    if (code === 96 || code === 99) return "zivatar jégesővel";
    return "kód " + code;
  }

  async function getJSON(url, options) {
    const r = await fetch(url, Object.assign({ cache: "no-store" }, options || {}));
    if (!r.ok) throw new Error("HTTP " + r.status);
    return r.json();
  }

  // ---------- elrendezés: eszközönként (localStorage) – oldalpanel (bezárható) vagy kompakt (buborék a gép mellett)
  const LAYER_KEY = "airspace.layer";
  const LAYOUT_KEY = "airspace.layout";
  const PANEL_KEY = "airspace.panel";
  const LITE_KEY = "airspace.lite";

  function loadPref(key) {
    try { return localStorage.getItem(key); } catch (e) { return null; }
  }
  function savePref(key, value) {
    try { localStorage.setItem(key, value); } catch (e) { /* privát mód: nem baj */ }
  }

  let layout = loadPref(LAYOUT_KEY) === "compact" ? "compact" : "panel";
  let panelOpen = loadPref(PANEL_KEY) !== "closed";

  // Lite mód gyenge eszközre: a legkönnyebb térkép, animációk nélkül, ritkább frissítéssel és rajzolással.
  // Váltáskor az oldal újratölt, így az időzítők egyszerű konstansok maradhatnak.
  const lite = loadPref(LITE_KEY) === "1";
  const AIRCRAFT_POLL_MS = lite ? Math.max(cfg.aircraft_poll_ms, 10000) : cfg.aircraft_poll_ms;
  const WEATHER_POLL_MS = lite ? 5 * 60 * 1000 : 60 * 1000;
  const TICK_MS = lite ? 1000 : 250;       // gépváltás és visszaszámláló
  const UI_MS = lite ? 5000 : 1000;        // óra (csak perc) és állapotsor
  const LITE_LAYER = "dark-plain";        // egyetlen réteg, szűrő és felirat-réteg nélkül
  const showPanel = () => layout === "panel" && panelOpen;
  // Kell-e kiemelt gép (és vele váltás, részletek): bezárt panelnél nincs hol megmutatni.
  const focusActive = () => layout === "compact" || panelOpen;

  function layoutClasses() {
    document.body.classList.toggle("layout-compact", layout === "compact");
    document.body.classList.toggle("panel-closed", layout === "panel" && !panelOpen);
    document.body.classList.toggle("lite", lite);
  }
  layoutClasses(); // még a térkép előtt, hogy rögtön a végleges méretével induljon

  // ---------- térkép
  const map = L.map("map", {
    zoomControl: false,
    zoomAnimation: false,      // gyenge GPU-n az animációk akadnak
    fadeAnimation: false,
    markerZoomAnimation: false,
    preferCanvas: true,
    zoomSnap: 0.5,
    inertiaMaxSpeed: 1500,     // alapból végtelen: egy erős pöccintés több ezer km-re lökné a térképet
  });

  // Alapnézet: a beállított nagyítás, vagy (zoom = 0) akkora, hogy a figyelt kör kitöltse a térképet.
  // Az automatikus nagyítás a képernyő méretéhez igazodik, így telefonon és nagy kijelzőn is jó.
  const HOME_BOUNDS = CENTER ? CENTER.toBounds(cfg.radius_km * 2000) : null;
  const homeZoom = () => {
    if (!HOME_BOUNDS) return 2;
    return cfg.zoom > 0 ? cfg.zoom : map.getBoundsZoom(HOME_BOUNDS, false, L.point(16, 16));
  };
  if (CENTER) map.setView(CENTER, homeZoom());
  else map.setView([30, 0], 2); // helyszín nélkül világtérkép, amíg a beállításokban meg nem adják

  // ---------- alaptérkép + felirat-réteg; a választás eszközönként megmarad (localStorage)
  const layers = cfg.layers || [];
  map.createPane("labels");
  map.getPane("labels").style.zIndex = 350;        // a csempék (200) és a radar fölött, a körök (400) alatt
  map.getPane("labels").style.pointerEvents = "none";

  let baseLayer = null;
  let labelsLayer = null;
  let currentLayer = null;

  // Lite módban a választástól függetlenül a legkevesebb erőforrást igénylő térkép.
  function liteLayer() {
    return layers.find((l) => l.id === LITE_LAYER) || layers.find((l) => !l.filter && !l.labels) || layers[0];
  }

  function setLayer(id, remember) {
    const def = lite ? liteLayer()
      : layers.find((l) => l.id === id) || layers.find((l) => l.id === cfg.default_layer) || layers[0];
    if (!def || def.id === currentLayer) return;
    if (baseLayer) map.removeLayer(baseLayer);
    if (labelsLayer) map.removeLayer(labelsLayer);
    baseLayer = L.tileLayer(def.url, {
      maxZoom: cfg.tile_max_zoom,
      maxNativeZoom: def.max_native_zoom,
      attribution: def.attribution,
      className: def.filter ? "tiles-" + def.filter : "",
      zIndex: 1,
    }).addTo(map);
    labelsLayer = def.labels
      ? L.tileLayer(def.labels.url, {
        pane: "labels",
        maxZoom: cfg.tile_max_zoom,
        maxNativeZoom: def.labels.max_native_zoom,
        attribution: def.labels.attribution || "",
      }).addTo(map)
      : null;
    currentLayer = def.id;
    if (remember) savePref(LAYER_KEY, def.id);
  }

  // Távolságkörök: sötét „glória” alatta, világos szaggatott vonal fölötte, így sötét és világos térképen
  // (műhold, domborzat, OSM) is jól látszik. A kör tetején a távolsága.
  if (CENTER) {
    map.createPane("rings");
    map.getPane("rings").style.zIndex = 420;        // a feliratok fölött, a gépek (450) alatt
    map.getPane("rings").style.pointerEvents = "none";
    const halo = { color: "#000000", opacity: 0.22, weight: 3, fill: false, interactive: false };
    const dash = { color: "#ffffff", opacity: 0.55, weight: 1.2, fill: false, dashArray: "5 7", interactive: false };
    const kmText = (km) => (Number.isInteger(km) ? nf0.format(km) : nf1.format(km)) + " km";
    [cfg.radius_km / 2, cfg.radius_km].forEach((km) => {
      L.circle(CENTER, Object.assign({ radius: km * 1000 }, halo)).addTo(map);
      L.circle(CENTER, Object.assign({ radius: km * 1000 }, dash)).addTo(map);
      const top = L.latLng(CENTER.lat + km / 111.32, CENTER.lng); // a kör legészakibb pontja
      L.marker(top, {
        pane: "rings",
        interactive: false,
        keyboard: false,
        icon: L.divIcon({ className: "ring-label", html: `<span>${kmText(km)}</span>`, iconSize: null }),
      }).addTo(map);
    });
    L.circleMarker(CENTER, {
      radius: 4, color: "#ffffff", weight: 2, fillColor: "#e5484d", fillOpacity: 1, interactive: false,
    }).addTo(map);
  }

  // ---------- radar réteg (RainViewer, free tier: max zoom 7 → felskálázzuk). Be/ki a beállításokban.
  let radarLayer = null;
  let radarPath = null;

  function updateRadar(radar) {
    if (!radar || !radar.host || !radar.path || radar.path === radarPath) return;
    radarPath = radar.path;
    const url = `${radar.host}${radar.path}/256/{z}/{x}/{y}/2/1_1.png`;
    if (radarLayer) {
      radarLayer.setUrl(url);
    } else {
      radarLayer = L.tileLayer(url, {
        opacity: 0.8,
        maxNativeZoom: 7,
        maxZoom: cfg.tile_max_zoom,
        zIndex: 5,
        className: "radar-tiles", // sötét térképen élénkítve (app.css)
        attribution: 'Weather data by <a href="https://www.rainviewer.com/">RainViewer</a>',
      }).addTo(map);
    }
  }

  // ---------- vezérlők: beállítások, panel be/ki, fényerő; a ⌂ csak elmozdított térképnél
  let homeBtn = null;
  let panelBtn = null;

  function recenter() {
    if (CENTER) map.setView(CENTER, homeZoom(), { animate: false });
  }

  // Eltér-e a nézet az alapnézettől: más nagyítás, vagy a középpont 30 px-nél messzebb került.
  function isMoved() {
    if (!CENTER) return false;
    if (Math.abs(map.getZoom() - homeZoom()) > 0.01) return true;
    const size = map.getSize();
    const c = map.latLngToContainerPoint(CENTER);
    return c.distanceTo(L.point(size.x / 2, size.y / 2)) > 30;
  }

  function syncHomeButton() {
    if (homeBtn) homeBtn.classList.toggle("hidden", !isMoved());
  }
  map.on("move moveend zoomend resize", syncHomeButton);

  const Controls = L.Control.extend({
    options: { position: "topleft" },
    onAdd: function () {
      const box = L.DomUtil.create("div", "ft-controls");
      L.DomEvent.disableClickPropagation(box);
      const gear = L.DomUtil.create("button", "ft-btn ft-icon", box);
      gear.textContent = "⚙";
      gear.title = "Beállítások";
      L.DomEvent.on(gear, "click", () => openSettings());
      if (cfg.brightness_enabled) { // csak ahol a backend vezérli a kijelzőt
        const bright = L.DomUtil.create("button", "ft-btn", box);
        bright.textContent = "☀";
        bright.title = "Fényerő";
        L.DomEvent.on(bright, "click", openBrightness);
      }
      // A ⌂ a sor végén: ha megjelenik vagy eltűnik, a többi gomb nem ugrik el.
      homeBtn = L.DomUtil.create("button", "ft-btn hidden", box);
      homeBtn.textContent = "⌂";
      homeBtn.title = "Vissza az alapnézetre";
      L.DomEvent.on(homeBtn, "click", recenter);
      return box;
    },
  });
  new Controls().addTo(map);
  syncHomeButton();

  // Panel be/ki: fül a térkép panel felőli szélén. A nyíl kifelé mutat, bezárt panelnél megfordul.
  panelBtn = L.DomUtil.create("button", "panel-toggle", map.getContainer());
  panelBtn.title = "Oldalpanel be/ki";
  panelBtn.setAttribute("aria-label", "Oldalpanel be/ki");
  panelBtn.innerHTML = '<svg viewBox="0 0 24 24" width="22" height="22" aria-hidden="true"><path d="M9 5l7 7-7 7" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"/></svg>';
  L.DomEvent.disableClickPropagation(panelBtn);
  L.DomEvent.on(panelBtn, "click", () => setPanelOpen(!panelOpen));

  // ---------- alaptérkép: eszközönként a beállításokban választható
  setLayer(loadPref(LAYER_KEY) || cfg.default_layer, false);

  // ---------- beállítások (⚙)
  // A figyelt terület, sugár, METAR, váltási idő és radar a szerveren tárolódik (minden eszközre érvényes);
  // az elrendezés és a térkép eszközönként (localStorage).
  const settingsBox = $("settings");
  const sForm = $("settings-form");
  const sField = (id) => $("s-" + id);
  let loadedValues = null; // a szerverről betöltött értékek: csak változás esetén mentünk és töltünk újra

  function settingsMessage(text, isError) {
    const m = $("s-msg");
    m.textContent = text || "";
    m.classList.toggle("hidden", !text);
    m.classList.toggle("error", !!isError);
  }

  // Tizedesvessző is jó (47,23). Pár bemásolásakor ("47.23, 11.40" vagy "47,23 11,40") mindkét mezőt kitölti.
  const toNum = (v) => {
    const t = String(v == null ? "" : v).trim().replace(",", ".");
    return t === "" ? NaN : Number(t);
  };
  const fmtCoord = (v) => (isNum(v) ? String(Math.round(v * 1e6) / 1e6) : "");

  function splitPair(text) {
    const t = text.trim();
    let m = t.match(/^(-?\d+(?:\.\d+)?)\s*[,;\s]\s*(-?\d+(?:\.\d+)?)$/); // pontos tizedesek, vessző/szóköz elválasztó
    if (m && m[1].includes(".") && m[2].includes(".")) return [m[1], m[2]];
    m = t.match(/^(-?\d+(?:[.,]\d+)?)\s*(?:;|\s)\s*(-?\d+(?:[.,]\d+)?)$/); // pontosvessző vagy szóköz elválasztó
    return m ? [m[1], m[2]] : null;
  }

  // Csak beillesztéskor (és mentéskor) bontjuk szét: gépelés közben a félkész szöveg is párnak látszana.
  function applyPair(text) {
    const pair = splitPair(text || "");
    if (!pair) return false;
    sField("lat").value = pair[0];
    sField("lon").value = pair[1];
    return true;
  }
  ["lat", "lon"].forEach((k) =>
    sField(k).addEventListener("paste", (e) => {
      const text = (e.clipboardData || window.clipboardData).getData("text");
      if (applyPair(text)) e.preventDefault();
    })
  );

  function fillSettings(v) {
    sField("lat").value = v.has_center ? fmtCoord(v.center_lat) : "";
    sField("lon").value = v.has_center ? fmtCoord(v.center_lon) : "";
    sField("radius").value = isNum(v.radius_km) ? Math.round(v.radius_km) : "";
    sField("metar").value = v.metar_station || "";
    sField("rotate").value = isNum(v.rotate_seconds) ? v.rotate_seconds : "";
    sField("radar").checked = !!v.radar_enabled;
  }

  function fillDevice() {
    sForm.querySelectorAll('input[name="layout"]').forEach((r) => { r.checked = r.value === layout; });
    const sel = sField("layer");
    sel.replaceChildren();
    for (const l of layers) {
      const o = el("option", null, l.name);
      o.value = l.id;
      o.selected = l.id === currentLayer;
      sel.appendChild(o);
    }
    sField("layer-row").classList.toggle("hidden", layers.length < 2);
    sField("lite").checked = lite;
    syncLiteField();
  }

  // Lite módban a térkép rögzített: a választó csak a lite térképet mutatja.
  function syncLiteField() {
    const on = sField("lite").checked;
    const sel = sField("layer");
    sel.disabled = on;
    if (on) sel.value = liteLayer().id;
    else if (!lite) sel.value = currentLayer;
  }
  sField("lite").addEventListener("change", syncLiteField);

  async function openSettings() {
    settingsMessage("");
    loadedValues = null;
    fillDevice();
    settingsBox.classList.remove("hidden");
    $("s-server").classList.toggle("hidden", !cfg.settings_editable);
    if (!cfg.settings_editable) return;
    // Első indításkor (nincs helyszín) nem lehet bezárni: előbb meg kell adni.
    $("s-cancel").classList.toggle("hidden", !cfg.has_center);
    $("s-geo").classList.toggle("hidden", !(navigator.geolocation && window.isSecureContext));
    try {
      const st = await getJSON("/api/settings");
      loadedValues = st.values;
      fillSettings(st.values);
      $("s-reset").classList.toggle("hidden", !st.customized);
      if (!cfg.has_center) settingsMessage("Add meg a figyelt terület közepét – erre nincs alapérték.");
    } catch (e) {
      settingsMessage("A beállítások nem tölthetők be: " + e.message, true);
    }
  }

  function closeSettings() {
    if (!cfg.has_center && cfg.settings_editable) return;
    settingsBox.classList.add("hidden");
  }

  function readSettingsForm() {
    applyPair(sField("lat").value) || applyPair(sField("lon").value);
    const lat = toNum(sField("lat").value);
    const lon = toNum(sField("lon").value);
    if (!isNum(lat) || !isNum(lon)) throw new Error("Add meg a középpont szélességét és hosszúságát (tizedesfok).");
    return {
      has_center: true,
      center_lat: lat,
      center_lon: lon,
      radius_km: toNum(sField("radius").value),
      metar_station: sField("metar").value.trim().toUpperCase(),
      rotate_seconds: toNum(sField("rotate").value),
      radar_enabled: sField("radar").checked,
    };
  }

  function serverChanged(v) {
    const o = loadedValues;
    if (!o) return true;
    const same = (a, b) => Math.abs(a - b) < 1e-6;
    return !o.has_center || !same(o.center_lat, v.center_lat) || !same(o.center_lon, v.center_lon) ||
      !same(o.radius_km, v.radius_km) || (o.metar_station || "") !== v.metar_station ||
      !same(o.rotate_seconds, v.rotate_seconds) || !!o.radar_enabled !== v.radar_enabled;
  }

  async function sendSettings(method, body) {
    const r = await fetch("/api/settings", {
      method,
      cache: "no-store",
      headers: { "Content-Type": "application/json", "X-Requested-With": "airspace" },
      body: body ? JSON.stringify(body) : undefined,
    });
    const data = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(data.error || "HTTP " + r.status);
    return data;
  }

  // Az eszköz-beállítások azonnal érvényesek; csak a lite mód váltása tölt újra. Visszaadja, kell-e újratöltés.
  function applyDeviceSettings() {
    const checked = sForm.querySelector('input[name="layout"]:checked');
    const wantLite = sField("lite").checked;
    if (wantLite !== lite) {
      savePref(LITE_KEY, wantLite ? "1" : "0");
      if (checked) savePref(LAYOUT_KEY, checked.value);
      if (!wantLite && sField("layer").value) savePref(LAYER_KEY, sField("layer").value);
      return true;
    }
    if (!lite && sField("layer").value) setLayer(sField("layer").value, true);
    if (checked && checked.value !== layout) {
      layout = checked.value;
      savePref(LAYOUT_KEY, layout);
      applyLayout();
    }
    return false;
  }

  sForm.addEventListener("submit", async (e) => {
    e.preventDefault();
    let values = null;
    if (cfg.settings_editable) {
      try {
        values = readSettingsForm();
      } catch (err) {
        settingsMessage(err.message, true);
        return;
      }
    }
    const reload = applyDeviceSettings();
    if (!values || !serverChanged(values)) {
      if (reload) location.reload();
      else closeSettings();
      return;
    }
    settingsMessage("Mentés…");
    try {
      await sendSettings("POST", values);
      settingsMessage("Elmentve, újratöltés…");
      location.reload();
    } catch (err) {
      settingsMessage(err.message, true);
    }
  });

  $("s-reset").addEventListener("click", async () => {
    settingsMessage("Visszaállítás…");
    try {
      await sendSettings("DELETE");
      location.reload();
    } catch (err) {
      settingsMessage(err.message, true);
    }
  });

  $("s-cancel").addEventListener("click", closeSettings);
  settingsBox.addEventListener("click", (e) => { if (e.target === settingsBox) closeSettings(); });
  document.addEventListener("keydown", (e) => { if (e.key === "Escape") closeSettings(); });

  $("s-mapcenter").addEventListener("click", () => {
    const c = map.getCenter();
    sField("lat").value = fmtCoord(c.lat);
    sField("lon").value = fmtCoord(c.lng);
  });

  $("s-geo").addEventListener("click", () => {
    settingsMessage("Helymeghatározás…");
    navigator.geolocation.getCurrentPosition(
      (pos) => {
        sField("lat").value = fmtCoord(pos.coords.latitude);
        sField("lon").value = fmtCoord(pos.coords.longitude);
        settingsMessage("");
      },
      (err) => settingsMessage("A helymeghatározás nem sikerült: " + err.message, true),
      { enableHighAccuracy: false, timeout: 15000 }
    );
  });

  if (!cfg.has_center && cfg.settings_editable) openSettings();

  // Ha egy ideig (idle_recenter_ms) senki nem nyúl a térképhez, visszaáll az alapnézetre. 0 = kikapcsolva.
  let lastInteraction = Date.now();
  ["pointerdown", "touchstart", "wheel"].forEach((ev) =>
    map.getContainer().addEventListener(ev, () => { lastInteraction = Date.now(); }, { passive: true })
  );
  if (cfg.idle_recenter_ms > 0) {
    setInterval(() => {
      if (Date.now() - lastInteraction < cfg.idle_recenter_ms) return;
      if (isMoved()) recenter();
    }, 5000);
  }

  // ---------- fényerő
  const brightBox = $("bright");
  const brightRange = $("bright-range");
  let brightCloseTimer = null;
  let brightSendTimer = null;

  brightRange.min = String(cfg.min_brightness || 5);

  function showBrightValue(p) {
    $("bright-val").textContent = isNum(p) ? `${p}%` : "";
    if (isNum(p)) brightRange.value = String(p);
  }

  function keepBrightOpen() {
    clearTimeout(brightCloseTimer);
    brightCloseTimer = setTimeout(closeBrightness, 15000);
  }

  function closeBrightness() {
    clearTimeout(brightCloseTimer);
    brightBox.classList.add("hidden");
  }

  function brightMessage(text) {
    const msg = $("bright-msg");
    msg.textContent = text || "";
    msg.classList.toggle("hidden", !text);
  }

  async function sendBrightness(p) {
    try {
      const r = await getJSON("/api/brightness", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ percent: p }),
      });
      showBrightValue(r.percent);
    } catch (e) {
      brightMessage("Nem sikerült beállítani a fényerőt.");
    }
  }

  async function openBrightness() {
    brightBox.classList.remove("hidden");
    brightMessage("");
    keepBrightOpen();
    try {
      const r = await getJSON("/api/brightness");
      if (!r.available) brightMessage(r.error || "Itt nem állítható a fényerő.");
      showBrightValue(r.percent);
    } catch (e) {
      brightMessage("A szerver nem válaszol.");
    }
  }

  brightBox.addEventListener("click", (e) => { if (e.target === brightBox) closeBrightness(); });
  brightRange.addEventListener("input", () => {
    keepBrightOpen();
    const p = parseInt(brightRange.value, 10);
    $("bright-val").textContent = `${p}%`;
    clearTimeout(brightSendTimer);
    brightSendTimer = setTimeout(() => sendBrightness(p), 150);
  });
  brightBox.querySelectorAll(".presets button").forEach((b) =>
    b.addEventListener("click", () => {
      keepBrightOpen();
      sendBrightness(parseInt(b.dataset.p, 10));
    })
  );

  // ---------- repülők állapota
  const planes = new Map(); // hex -> { data, fixTime, offLat, offLon, blendStart }
  let serverOffset = 0;      // szerveridő - kliensidő (mp)
  let selectedHex = null;
  let lastUpdate = null;
  let lastOk = true;
  let lastError = null;

  const serverNow = () => Date.now() / 1000 + serverOffset;

  function predict(a, fixTime, t) {
    if (a.ground || !isNum(a.gs) || !isNum(a.track)) return { lat: a.lat, lon: a.lon };
    const dt = Math.min(Math.max(t - fixTime, 0), MAX_EXTRAPOLATE_S);
    const d = a.gs * KT_TO_MS * dt;
    const tr = (a.track * Math.PI) / 180;
    return {
      lat: a.lat + (d * Math.cos(tr)) / M_PER_DEG,
      lon: a.lon + (d * Math.sin(tr)) / (M_PER_DEG * Math.cos((a.lat * Math.PI) / 180)),
    };
  }

  function currentPos(p, nowMs) {
    const base = predict(p.data, p.fixTime, serverNow());
    const k = Math.max(0, 1 - (nowMs - p.blendStart) / BLEND_MS);
    return { lat: base.lat + p.offLat * k, lon: base.lon + p.offLon * k };
  }

  function applyAircraft(payload) {
    // Valaki (akár egy másik eszközről) módosította a beállításokat: újratöltés az új helyszínnel.
    if (isNum(payload.settings_rev) && payload.settings_rev !== cfg.settings_rev) {
      location.reload();
      return;
    }
    if (isNum(payload.server_time)) serverOffset = payload.server_time - Date.now() / 1000;
    const nowMs = performance.now();
    const ref = isNum(payload.updated) ? payload.updated : serverNow();
    const seen = new Set();

    for (const a of payload.aircraft || []) {
      seen.add(a.hex);
      const fixTime = ref - (a.seen_pos || 0);
      const prev = planes.get(a.hex);
      let offLat = 0;
      let offLon = 0;
      if (prev) {
        const cur = currentPos(prev, nowMs);
        const next = predict(a, fixTime, serverNow());
        offLat = cur.lat - next.lat;
        offLon = cur.lon - next.lon;
        if (Math.abs(offLat) > 0.05 || Math.abs(offLon) > 0.05) { offLat = 0; offLon = 0; } // nagy ugrásnál nincs simítás
      }
      planes.set(a.hex, { data: a, fixTime, offLat, offLon, blendStart: nowMs });
    }
    for (const hex of Array.from(planes.keys())) {
      if (!seen.has(hex)) planes.delete(hex);
    }

    lastUpdate = payload.updated;
    lastOk = payload.ok !== false;
    lastError = payload.error || null;
    rotationTick();
    renderList();
    renderFocus();
    renderStatus();
    requestDraw();
  }

  // ---------- kiemelt gép: automatikus váltás + koppintásra rögzítés
  const rot = { mode: "auto", until: 0, nextAt: 0 };
  const visited = new Set();

  function rotationOrder() {
    return Array.from(planes.values(), (p) => p.data)
      .filter((a) => !(cfg.rotate_skip_ground && a.ground))
      .sort((a, b) => a.dist_nm - b.dist_nm)
      .map((a) => a.hex);
  }

  // Gépváltáskor a kártya tartalma becsúszik (csak opacity/transform: a gyenge GPU-t is kíméli).
  function animateFocus() {
    const box = $("focus");
    box.classList.remove("swap");
    void box.offsetWidth; // újraindítja a CSS animációt
    box.classList.add("swap");
  }

  function setSelected(hex) {
    if (hex === selectedHex) return;
    const swapped = selectedHex && hex;
    selectedHex = hex;
    renderFocus();
    if (swapped) animateFocus();
    if (hex) animateBubble();
    requestDraw(); // a kijelölő kör és a buborék azonnal kövesse
    renderList();
    if (hex) {
      loadDetails(hex);
      const next = rotationOrder().find((h) => !visited.has(h) && h !== hex);
      if (next) loadDetails(next); // a következőt előre betöltjük, hogy a fotó azonnal meglegyen
    }
  }

  function advance() {
    const order = rotationOrder();
    rot.nextAt = Date.now() + cfg.rotate_ms;
    if (!order.length) {
      setSelected(null);
      return;
    }
    let next = order.find((h) => !visited.has(h) && h !== selectedHex);
    if (!next) {
      visited.clear();
      next = order.find((h) => h !== selectedHex) || order[0];
    }
    visited.add(next);
    setSelected(next);
  }

  function holdOn(hex) {
    rot.mode = "hold";
    rot.until = Date.now() + cfg.hold_ms;
    setSelected(hex);
    renderFocus();
    requestDraw(); // a kör színe: rögzítve kék
  }

  function resumeRotation() {
    rot.mode = "auto";
    advance();
  }

  function rotationTick() {
    if (!focusActive()) return; // bezárt panelnél szünetel
    const now = Date.now();
    const selectedGone = !selectedHex || !planes.has(selectedHex);
    if (rot.mode === "hold" && (selectedGone || now >= rot.until)) {
      rot.mode = "auto";
      rot.nextAt = now;
    }
    if (rot.mode === "auto" && (now >= rot.nextAt || selectedGone)) advance();
    renderProgress(now);
  }
  setInterval(rotationTick, TICK_MS);

  function onTap(hex) {
    lastInteraction = Date.now();
    if (!focusActive()) {
      // Bezárt panelnél egy gépre koppintás kinyitja a panelt, és azt a gépet mutatja.
      if (hex) {
        setPanelOpen(true);
        holdOn(hex);
      }
      return;
    }
    if (!hex) {
      if (rot.mode === "hold") resumeRotation(); // üres helyre koppintás: vissza az automatára
      return;
    }
    if (hex === selectedHex && rot.mode === "hold") resumeRotation();
    else holdOn(hex);
  }

  // ---------- elrendezés váltása
  // Elrendezés-váltás animáció nélkül (induláskor és a beállításokból).
  function applyLayout() {
    const wasHome = !isMoved();
    layoutClasses();
    syncPanelButton();
    syncLayoutState();
    syncMapSize(wasHome, false);
  }

  function syncPanelButton() {
    if (!panelBtn) return;
    panelBtn.classList.toggle("hidden", layout !== "panel");
    panelBtn.classList.toggle("closed", !panelOpen);
    panelBtn.setAttribute("aria-expanded", String(panelOpen));
  }

  // Kiemelt gép, váltás, időjárás: csak ha van hol megmutatni.
  function syncLayoutState() {
    if (!focusActive()) {
      setSelected(null); // nincs hol megmutatni: a váltás és a részletek betöltése szünetel
    } else {
      rot.mode = "auto";
      rot.nextAt = 0;
      rotationTick();
      renderAll();
    }
    if (weatherWaiting && weatherNeeded()) pollWeather();
  }

  // A térkép az új méretéhez: ha alapnézetben volt, ott is marad (az új mérethez igazítva).
  function syncMapSize(wasHome, smooth) {
    map.invalidateSize({ animate: false, pan: !smooth });
    resizeCanvas();
    if (wasHome && CENTER) {
      if (smooth && !lite && Math.abs(map.getZoom() - homeZoom()) < 0.01) map.panTo(CENTER, { animate: true, duration: 0.3 });
      else recenter();
    }
    syncHomeButton();
  }

  // ---------- panel be/ki animációval: a panel oszlopa (állóban sora) a mért méretről 0-ra zsugorodik, vagy fordítva.
  // A panel közben megtartja a méretét, így a tartalma nem tördelődik át, csak kicsúszik / becsúszik.
  const PANEL_ANIM_MS = 300;
  const reducedMotion = window.matchMedia ? window.matchMedia("(prefers-reduced-motion: reduce)") : { matches: true };
  let panelAnimating = false;

  function animatePanel(open, done) {
    const app = $("app");
    const panel = $("panel");
    if (lite || reducedMotion.matches) {
      layoutClasses();
      done();
      return;
    }
    const portrait = window.matchMedia("(orientation: portrait)").matches;
    const prop = portrait ? "gridTemplateRows" : "gridTemplateColumns";
    const dim = portrait ? "height" : "width";
    if (open) layoutClasses(); // a panel megjelenik, hogy le lehessen mérni
    const rect = panel.getBoundingClientRect();
    const size = Math.round(portrait ? rect.height : rect.width);
    panel.style[dim] = size + "px";
    panel.style.flex = "none";
    app.style.transition = "none";
    app.style[prop] = `minmax(0, 1fr) ${open ? 0 : size}px`;
    void app.offsetWidth; // a kezdőállapot érvényesítése
    app.style.transition = `grid-template-${portrait ? "rows" : "columns"} ${PANEL_ANIM_MS}ms ease`;
    app.style[prop] = `minmax(0, 1fr) ${open ? size : 0}px`;

    panelAnimating = true;
    const started = performance.now();
    let finished = false;
    const step = () => {
      if (finished) return;
      map.invalidateSize({ animate: false, pan: false }); // a térkép bal felső sarka helyben marad, nem ugrál
      resizeCanvas();
      if (performance.now() - started < PANEL_ANIM_MS + 50) requestAnimationFrame(step);
    };
    requestAnimationFrame(step);
    const finish = (e) => {
      if (finished || (e && e.target !== app)) return; // a gyerekek (pl. a nyíl) transitionend-je felbuborékozik
      finished = true;
      app.removeEventListener("transitionend", finish);
      app.style.transition = "";
      app.style[prop] = "";
      panel.style[dim] = "";
      panel.style.flex = "";
      if (!open) layoutClasses();
      panelAnimating = false;
      done();
    };
    app.addEventListener("transitionend", finish);
    setTimeout(finish, PANEL_ANIM_MS + 150); // ha a böngésző nem animálja a rácsot, akkor is lezárul
  }

  function setPanelOpen(open) {
    if (open === panelOpen || panelAnimating) return;
    const wasHome = !isMoved();
    panelOpen = open;
    savePref(PANEL_KEY, open ? "open" : "closed");
    syncPanelButton(); // a nyíl azonnal megfordul
    if (open) {
      syncLayoutState(); // a tartalom már frissen csússzon be
      animatePanel(true, () => syncMapSize(wasHome, true));
    } else {
      animatePanel(false, () => {
        syncLayoutState();
        syncMapSize(wasHome, true);
      });
    }
  }

  function renderAll() {
    renderClock();
    renderList();
    renderFocus();
    renderStatus();
    if (lastWeather) renderWeather(lastWeather);
  }

  // ---------- típus, fotó, útvonal (a szerver cache-eli)
  const details = new Map(); // hex -> { callsign, status, data, at }

  async function loadDetails(hex) {
    if (!cfg.lookup_enabled) return;
    const p = planes.get(hex);
    if (!p) return;
    const callsign = p.data.callsign || "";
    const cur = details.get(hex);
    if (cur && cur.callsign === callsign) {
      if (cur.status === "ok" || cur.status === "loading") return;
      if (cur.status === "error" && Date.now() - cur.at < DETAILS_RETRY_MS) return;
    }
    details.set(hex, { callsign, status: "loading", data: null, at: Date.now() });
    try {
      const data = await getJSON(`/api/details/${hex}.json?callsign=${encodeURIComponent(callsign)}`);
      details.set(hex, { callsign, status: "ok", data, at: Date.now() });
      const photo = data.aircraft && data.aircraft.photo;
      if (photo) new Image().src = photo; // előtöltés
    } catch (e) {
      details.set(hex, { callsign, status: "error", data: null, at: Date.now() });
    }
    if (hex === selectedHex) renderFocus();
  }

  // ---------- canvas réteg
  let drawQueued = false;
  let drawTimer = null;
  let maxPxPerSec = 0; // a leggyorsabb látható gép sebessége a képernyőn (az utolsó rajzoláskor)
  const canvas = document.createElement("canvas");
  canvas.className = "plane-layer";
  map.getContainer().appendChild(canvas);
  const ctx = canvas.getContext("2d");

  function resizeCanvas() {
    const size = map.getSize();
    const dpr = window.devicePixelRatio || 1;
    canvas.width = Math.round(size.x * dpr);
    canvas.height = Math.round(size.y * dpr);
    canvas.style.width = size.x + "px";
    canvas.style.height = size.y + "px";
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.lineJoin = "round";
    requestDraw(); // az átméretezés törli a vásznat
  }
  map.on("resize", resizeCanvas);
  resizeCanvas();

  // ---------- gépikonok: orral felfelé (0° = észak), ~22 px. A fajtát az ADS-B kategóriából
  // (A1 könnyű, A5 nehéz, A7 helikopter, B1 vitorlázó, B2 ballon, B6 drón, C* földi jármű) vagy a típuskódból tudjuk.
  const SHAPES = {
    jet: new Path2D("M0,-11 L2,-4 L10,2 L10,4 L2,1 L1.5,7 L4,9.5 L4,11 L0,10 L-4,11 L-4,9.5 L-1.5,7 L-2,1 L-10,4 L-10,2 L-2,-4 Z"),
    light: new Path2D("M0,-10 L1.6,-8.5 L1.6,-4.5 L11,-4 L11,-1.5 L1.6,-1 L1,6 L4.5,6.5 L4.5,8.5 L0,9 L-4.5,8.5 L-4.5,6.5 L-1,6 L-1.6,-1 L-11,-1.5 L-11,-4 L-1.6,-4.5 L-1.6,-8.5 Z"),
    glider: new Path2D("M0,-8 L1,-6 L1,-3 L14,-2.6 L14,-1.4 L1,-1 L0.6,7.5 L3.5,8 L3.5,9.5 L-3.5,9.5 L-3.5,8 L-0.6,7.5 L-1,-1 L-14,-1.4 L-14,-2.6 L-1,-3 L-1,-6 Z"),
    heli: new Path2D("M0,-8 C3,-8 3.6,-4 3.6,-1 C3.6,2 2.2,4 1,4.6 L0.7,10 L3.2,10.5 L3.2,12 L-3.2,12 L-3.2,10.5 L-0.7,10 L-1,4.6 C-2.2,4 -3.6,2 -3.6,-1 C-3.6,-4 -3,-8 0,-8 Z"),
    balloon: new Path2D("M0,-10 C6,-10 8,-6 8,-3 C8,1 3,4 1.5,6 L-1.5,6 C-3,4 -8,1 -8,-3 C-8,-6 -6,-10 0,-10 Z M-2,7.5 L2,7.5 L2,10 L-2,10 Z"),
    drone: new Path2D("M-6.4,-7.8 L-1.5,-2.9 L1.5,-2.9 L6.4,-7.8 L7.8,-6.4 L2.9,-1.5 L2.9,1.5 L7.8,6.4 L6.4,7.8 L1.5,2.9 L-1.5,2.9 L-6.4,7.8 L-7.8,6.4 L-2.9,1.5 L-2.9,-1.5 L-7.8,-6.4 Z"),
    ground: new Path2D("M-3,-6 L3,-6 Q4,-6 4,-5 L4,5 Q4,6 3,6 L-3,6 Q-4,6 -4,5 L-4,-5 Q-4,-6 -3,-6 Z"),
  };

  // Ha a kategória hiányzik (sok forrás nem adja), a típuskód alapján döntünk.
  const HELI_TYPES = /^(EC\d\d|H1[2-7]\d|H160|AS3[25B]|AS5[05]|AS65|A109|A119|A129|A139|A149|A169|A189|AW\d\d|B06T?|B47G|B105|B212|B222|B230|B407|B412|B427|B429|B430|B505|BK17|R22|R44|R66|S61|S64|S76|S92|H47|H60|H64|UH1|MI\d+|KA\d\d|NH90|EH10|LYNX|PUMA|G2CA|EN28|EN48|HUCO|MD52|MD60|H500|H269|CDUS|K126|KMAX|ALO\d|ALLI|GAZL|SUCO|TIGR)$/;
  const LIGHT_TYPES = /^(C1\d\d|C2[01]\d|P28|PA\d\d|DA[24]\d|DA20|SR2\d|DR40|TB\d\d?|BE3\d|M20|C42|PC6|DV20|AT\d|WT9|SIRA|P92|P2002|P208|CRUZ|EV97|TL20|AQUI|G115|Z42|Z43|HR20|DIMO|SF25)/;
  const GLIDER_TYPES = /^(GLID|DG\d|LS\d|ASK\d|ASW\d|ASG\d|ARCP|DUO|VENT|NIMB|JS\d)/;

  function shapeOf(a) {
    const c = a.category || "";
    const t = (a.type || "").toUpperCase();
    if (c === "A7" || HELI_TYPES.test(t)) return "heli";
    if (c === "B1" || GLIDER_TYPES.test(t)) return "glider";
    if (c === "B2" || t === "BALL") return "balloon";
    if (c === "B6") return "drone";
    if (c.startsWith("C") || t === "GRND" || t === "SERV") return "ground";
    if (c === "A1" || c === "B4" || LIGHT_TYPES.test(t)) return "light";
    if (c === "A5") return "heavy";
    return "jet";
  }

  let lastScreen = [];

  function drawPlane(x, y, a, selected, nowMs) {
    const shape = shapeOf(a);
    ctx.save();
    ctx.translate(x, y);
    if (EMERGENCY.has(a.squawk)) {
      ctx.beginPath();
      ctx.arc(0, 0, 19, 0, Math.PI * 2);
      ctx.strokeStyle = "#ff5c5c";
      ctx.lineWidth = 3;
      ctx.stroke();
    }
    if (selected) {
      ctx.beginPath();
      ctx.arc(0, 0, shape === "heavy" ? 18 : 15, 0, Math.PI * 2);
      ctx.strokeStyle = rot.mode === "hold" ? "#4fc3f7" : "#ffffff";
      ctx.lineWidth = 2;
      ctx.stroke();
    }
    // A ballon és a földi jármű iránya nem érdekes (vagy nincs): nem forgatjuk.
    if (shape !== "balloon") ctx.rotate(((isNum(a.track) ? a.track : 0) * Math.PI) / 180);
    if (shape === "heavy") ctx.scale(1.3, 1.3);
    const path = SHAPES[shape === "heavy" ? "jet" : shape];
    ctx.fillStyle = altColor(a);
    ctx.strokeStyle = "rgba(0,0,0,0.75)";
    ctx.lineWidth = shape === "heavy" ? 0.8 : 1;
    ctx.fill(path);
    ctx.stroke(path);
    if (shape === "heli") {
      // Forgó rotor: két lapát a törzs közepén (a földön áll).
      const ang = a.ground || lite ? 0.4 : (nowMs / 1000) * 7; // lite: álló rotor
      ctx.save();
      ctx.translate(0, -1.5);
      ctx.rotate(ang);
      ctx.strokeStyle = "rgba(0,0,0,0.8)";
      ctx.lineWidth = 3;
      ctx.beginPath();
      ctx.moveTo(-11, 0); ctx.lineTo(11, 0);
      ctx.moveTo(0, -11); ctx.lineTo(0, 11);
      ctx.stroke();
      ctx.strokeStyle = altColor(a);
      ctx.lineWidth = 1.4;
      ctx.stroke();
      ctx.restore();
    }
    ctx.restore();

    if (selected && layout === "compact") return; // a buborék úgyis kiírja
    const lx = x + (shape === "heavy" ? 16 : 13);
    ctx.font = "11px 'DejaVu Sans', sans-serif";
    ctx.lineWidth = 3;
    ctx.strokeStyle = "rgba(0,0,0,0.85)";
    ctx.fillStyle = "#e6edf3";
    const name = label(a);
    ctx.strokeText(name, lx, y - 2);
    ctx.fillText(name, lx, y - 2);
    const alt = fmtAlt(a);
    if (alt !== "–") {
      ctx.fillStyle = "#9fb0c0";
      ctx.strokeText(alt, lx, y + 11);
      ctx.fillText(alt, lx, y + 11);
    }
  }

  // ---------- kompakt nézet: szövegbuborék a kiemelt gép mellett
  const bubble = el("div", "bubble hidden");
  const bubbleCard = el("div", "bubble-card");
  const bubbleParts = {};
  for (const k of ["cs", "op", "type", "route", "cities", "data"]) {
    bubbleParts[k] = el("div", "b-" + k);
    bubbleCard.appendChild(bubbleParts[k]);
  }
  const bubbleBar = el("div", "b-progress");
  bubbleParts.progress = el("div");
  bubbleBar.appendChild(bubbleParts.progress);
  bubbleCard.appendChild(bubbleBar);
  bubble.appendChild(bubbleCard);
  map.getContainer().appendChild(bubble);
  L.DomEvent.disableClickPropagation(bubble);
  bubble.addEventListener("click", () => onTap(selectedHex)); // koppintás: rögzítés / vissza az automatára

  function setText(node, text) {
    node.textContent = text || "";
    node.classList.toggle("hidden", !text);
  }

  function renderBubble() {
    const p = layout === "compact" && selectedHex ? planes.get(selectedHex) : null;
    if (!p) {
      bubble.classList.add("hidden");
      return;
    }
    const a = p.data;
    const d = details.get(a.hex);
    const info = d && d.status === "ok" ? d.data : null;
    const ac = info && info.aircraft;
    const route = info && info.route;
    bubble.classList.remove("hidden");
    bubble.classList.toggle("emergency", EMERGENCY.has(a.squawk));
    setText(bubbleParts.cs, label(a));
    setText(bubbleParts.op, (route && route.airline) || (ac && ac.owner) || "");
    const tt = typeText(a, ac);
    setText(bubbleParts.type, tt === "–" ? "" : tt);
    if (route && (route.origin || route.destination)) {
      const [oc, ocity] = airportParts(route.origin);
      const [dc, dcity] = airportParts(route.destination);
      setText(bubbleParts.route, `${oc} → ${dc}`);
      setText(bubbleParts.cities, ocity || dcity ? `${ocity || "?"} – ${dcity || "?"}` : "");
    } else {
      setText(bubbleParts.route, "");
      setText(bubbleParts.cities, "");
    }
    setText(bubbleParts.data, `${fmtAlt(a)} · ${fmtSpeed(a)}`);
    renderProgress(Date.now());
  }

  function animateBubble() {
    if (layout !== "compact") return;
    bubbleCard.classList.remove("swap");
    void bubbleCard.offsetWidth;
    bubbleCard.classList.add("swap");
  }

  // A gép mellé (jobbra, ha nem fér: balra), függőlegesen középre, a térkép szélein belül tartva.
  function positionBubble(sel, size) {
    if (bubble.classList.contains("hidden")) return;
    if (!sel) {
      bubble.style.visibility = "hidden"; // a kiemelt gép épp nincs a képen
      return;
    }
    const w = bubble.offsetWidth;
    const h = bubble.offsetHeight;
    const gap = 24;
    let x = sel.x + gap;
    if (x + w > size.x - 8) x = sel.x - gap - w;
    x = Math.max(8, Math.min(x, size.x - w - 8));
    const y = Math.max(8, Math.min(sel.y - h / 2, size.y - h - 8));
    bubble.style.transform = `translate(${Math.round(x)}px, ${Math.round(y)}px)`;
    bubble.style.visibility = "";
  }

  function draw(nowMs) {
    const size = map.getSize();
    ctx.clearRect(0, 0, size.x, size.y);

    // nyomvonalak
    ctx.lineWidth = 1.5;
    for (const p of planes.values()) {
      const trail = p.data.trail;
      if (!trail || trail.length < 2) continue;
      ctx.strokeStyle = altColor(p.data, p.data.hex === selectedHex ? 0.9 : 0.45);
      ctx.beginPath();
      for (let i = 0; i < trail.length; i++) {
        const c = map.latLngToContainerPoint([trail[i][0], trail[i][1]]);
        if (i === 0) ctx.moveTo(c.x, c.y);
        else ctx.lineTo(c.x, c.y);
      }
      const cur = currentPos(p, nowMs);
      const c = map.latLngToContainerPoint([cur.lat, cur.lon]);
      ctx.lineTo(c.x, c.y);
      ctx.stroke();
    }

    // gépek
    const screen = [];
    let selected = null;
    // méter / képernyőpixel a térkép közepén (Web Mercator)
    const mpp = (40075016.686 * Math.cos((map.getCenter().lat * Math.PI) / 180)) / (256 * Math.pow(2, map.getZoom()));
    let fastest = 0;
    for (const [hex, p] of planes) {
      const cur = currentPos(p, nowMs);
      const c = map.latLngToContainerPoint([cur.lat, cur.lon]);
      if (c.x < -60 || c.y < -60 || c.x > size.x + 60 || c.y > size.y + 60) continue;
      screen.push({ hex, x: c.x, y: c.y });
      if (!p.data.ground && isNum(p.data.gs)) fastest = Math.max(fastest, (p.data.gs * KT_TO_MS) / mpp);
      if (hex === selectedHex) selected = { x: c.x, y: c.y, a: p.data };
      else drawPlane(c.x, c.y, p.data, false, nowMs);
    }
    if (selected) drawPlane(selected.x, selected.y, selected.a, true, nowMs); // a kijelölt legyen felül
    positionBubble(selected, size);
    lastScreen = screen;
    maxPxPerSec = fastest;
  }

  // Rajzolás ütemezése: csak akkor ébred, amikor rajzolni kell (nem a kijelző 60–120 Hz-es ütemében).
  // Normál módban 15 kép/s. Lite módban annyi, hogy a leggyorsabb látható gép képkockánként ~1 px-t lépjen
  // (szokásos nagyításon ez 1–2 kép/s), térképmozgatáskor és új adatnál pedig azonnal.
  function requestDraw() {
    if (drawQueued) return;
    drawQueued = true;
    clearTimeout(drawTimer);
    requestAnimationFrame(frame); // rejtett lapon nem fut: a rajzolás magától szünetel
  }

  function nextDelay() {
    if (!lite) return FRAME_MS;
    const ms = maxPxPerSec > 0 ? 1000 / maxPxPerSec : 2000;
    return Math.min(2000, Math.max(200, ms));
  }

  function frame(ts) {
    drawQueued = false;
    draw(ts);
    clearTimeout(drawTimer);
    drawTimer = setTimeout(requestDraw, nextDelay());
  }
  map.on("move zoom resize viewreset", requestDraw);

  // Koppintás a térképen: a 30 px-en belüli legközelebbi gép
  map.on("click", (e) => {
    const pt = e.containerPoint;
    let best = null;
    let bestD = 30 * 30;
    for (const s of lastScreen) {
      const d = (s.x - pt.x) ** 2 + (s.y - pt.y) ** 2;
      if (d < bestD) { bestD = d; best = s.hex; }
    }
    onTap(best);
  });

  // ---------- panel
  function renderList() {
    if (!showPanel()) return;
    const list = $("aircraft-list");
    list.replaceChildren();
    let arr = Array.from(planes.values(), (p) => p.data).sort((a, b) => a.dist_nm - b.dist_nm);
    if (cfg.list_size > 0) arr = arr.slice(0, cfg.list_size); // FT_LIST_SIZE; 0 = mind (a lista görgethető)

    for (const a of arr) {
      const tr = el("tr", a.hex === selectedHex ? "sel" : "");
      const sw = el("span", "swatch");
      sw.style.background = altColor(a);
      const swCell = el("td", "c-sw");
      swCell.appendChild(sw);
      tr.append(
        swCell,
        el("td", "cs", label(a)),
        el("td", "ty", a.type || ""),
        el("td", "num al", fmtAlt(a)),
        el("td", "num di", nf0.format(a.dist_nm * NM_TO_KM) + " km")
      );
      tr.addEventListener("click", () => onTap(a.hex));
      list.appendChild(tr);
    }
    // A szám a listában láthatóakat mutatja; ha a lista korlátozott, az összeset is.
    const total = planes.size;
    $("count").textContent = !total ? "" : arr.length < total ? `(${arr.length} / ${total})` : `(${total})`;
  }

  let shownPhotoFor = null;

  function renderPhoto(hex, a, info) {
    const img = $("f-photo");
    const empty = $("f-photo-empty");
    const credit = $("f-credit");
    const photo = info && info.aircraft && info.aircraft.photo;
    const key = hex + "|" + (photo || "");
    empty.textContent = (info && info.aircraft && info.aircraft.icao_type) || a.type || "✈";
    if (key === shownPhotoFor) return;
    shownPhotoFor = key;
    img.classList.add("hidden");
    credit.classList.add("hidden");
    empty.classList.remove("hidden");
    img.onload = null;
    img.removeAttribute("src");
    if (!photo) return;
    img.onload = () => {
      if (shownPhotoFor !== key) return;
      img.classList.remove("hidden");
      credit.classList.remove("hidden");
      empty.classList.add("hidden");
    };
    img.onerror = () => {};
    img.src = photo;
  }

  function airportParts(ap) {
    if (!ap) return ["?", ""];
    return [ap.iata || ap.icao || "?", ap.city || ap.name || ""];
  }

  function renderFocus() {
    renderBubble();
    if (!showPanel()) return;
    const box = $("focus");
    const p = selectedHex ? planes.get(selectedHex) : null;
    $("focus-empty").classList.toggle("hidden", !!p || planes.size > 0);
    if (!p) {
      box.classList.add("hidden");
      return;
    }
    const a = p.data;
    const d = details.get(a.hex);
    const info = d && d.status === "ok" ? d.data : null;
    const ac = info && info.aircraft;
    const route = info && info.route;

    box.classList.remove("hidden");
    box.classList.toggle("emergency", EMERGENCY.has(a.squawk));
    $("f-callsign").textContent = label(a);
    $("f-airline").textContent = (route && route.airline) || (ac && ac.owner) || "";

    renderPhoto(a.hex, a, info);

    const routeBox = $("f-route");
    if (route && (route.origin || route.destination)) {
      const [oc, ocity] = airportParts(route.origin);
      const [dc, dcity] = airportParts(route.destination);
      $("f-orig-code").textContent = oc;
      $("f-orig-city").textContent = ocity;
      $("f-dest-code").textContent = dc;
      $("f-dest-city").textContent = dcity;
      routeBox.classList.remove("hidden");
    } else {
      routeBox.classList.add("hidden");
    }

    const rows = [
      ["Típus", typeText(a, ac), true],
      ["Magasság", fmtAlt(a)],
      ["Sebesség", fmtSpeed(a)],
      ["Függőleges", fmtVrate(a.vrate)],
      ["Irány", isNum(a.track) ? `${Math.round(a.track)}° ${dirText(a.track)}` : "–"],
      ["Távolság", fmtDist(a)],
      ["Lajstrom", (ac && ac.registration) || a.reg || "–"],
    ];
    if (EMERGENCY.has(a.squawk)) rows.push(["Squawk – vészhelyzet", a.squawk, true]);
    const grid = $("f-data");
    grid.replaceChildren();
    for (const [k, v, wide] of rows) {
      const item = el("div", wide ? "kv wide" : "kv");
      item.append(el("span", "k", k), el("span", "v", v));
      grid.appendChild(item);
    }
    renderProgress(Date.now());
  }

  function renderProgress(now) {
    if (!selectedHex) return;
    let frac;
    let modeText;
    const hold = rot.mode === "hold";
    if (hold) {
      const left = Math.max(0, rot.until - now);
      frac = left / cfg.hold_ms;
      modeText = `rögzítve · ${Math.ceil(left / 1000)} mp`;
    } else {
      frac = 1 - Math.max(0, rot.nextAt - now) / cfg.rotate_ms;
      modeText = "automatikus";
    }
    const scale = `scaleX(${Math.min(1, Math.max(0, frac)).toFixed(3)})`;
    if (layout === "compact") {
      bubbleParts.progress.style.transform = scale;
      bubble.classList.toggle("hold", hold);
      return;
    }
    const mode = $("f-mode");
    mode.textContent = modeText;
    mode.className = hold ? "mode hold" : "mode";
    $("f-progress").style.transform = scale;
  }

  function renderWeather(w) {
    lastWeather = w;
    updateRadar(w.radar);
    if (!showPanel()) return;
    const c = w.current || {};
    $("wx-temp").textContent = isNum(c.temperature_2m) ? `${Math.round(c.temperature_2m)}°C` : "–";
    $("wx-desc").textContent = wmoText(c.weather_code);
    const parts = [];
    if (isNum(c.wind_speed_10m)) {
      let wind = `${dirText(c.wind_direction_10m)} ${Math.round(c.wind_speed_10m)} km/h`;
      if (isNum(c.wind_gusts_10m) && c.wind_gusts_10m > c.wind_speed_10m + 5) wind += ` (${Math.round(c.wind_gusts_10m)})`;
      parts.push(wind);
    }
    if (isNum(c.cloud_cover)) parts.push(`☁ ${Math.round(c.cloud_cover)}%`);
    if (isNum(c.pressure_msl)) parts.push(`${Math.round(c.pressure_msl)} hPa`);
    $("wx-line").textContent = parts.join(" · ");

    const m = w.metar;
    const box = $("wx-metar");
    if (m && m.raw) {
      box.classList.remove("hidden");
      $("wx-raw").textContent = m.raw;
      const cat = $("wx-cat");
      cat.textContent = m.flight_category || m.station;
      cat.className = "cat " + (FLIGHT_CAT_CLASS[m.flight_category] || "");
    } else {
      box.classList.add("hidden");
    }
  }

  function renderClock() {
    if (!showPanel()) return;
    const d = new Date();
    $("time").textContent = d.toLocaleTimeString("hu-HU", { hour: "2-digit", minute: "2-digit" });
    $("date").textContent = d.toLocaleDateString("hu-HU", { weekday: "long", month: "long", day: "numeric" });
  }

  function renderStatus() {
    if (!showPanel()) return;
    const s = $("status");
    if (!isNum(lastUpdate)) {
      s.textContent = lastError || "Várakozás adatra…";
      s.className = "warn";
      return;
    }
    const age = Math.max(0, Math.round(serverNow() - lastUpdate));
    let text = `${planes.size} gép · frissítve ${age} mp-e`;
    if (!lastOk && lastError) text += ` · hiba: ${lastError}`;
    s.textContent = text;
    s.className = age > STALE_S || !lastOk ? "warn" : "";
  }

  // ---------- lekérések
  async function pollAircraft() {
    try {
      applyAircraft(await getJSON("/api/aircraft.json"));
    } catch (e) {
      lastOk = false;
      lastError = "a helyi szerver nem válaszol";
      renderStatus();
    } finally {
      setTimeout(pollAircraft, AIRCRAFT_POLL_MS);
    }
  }

  // Az időjárás a panelhez kell, a radar-réteg címe pedig a térképhez; ha egyik sem látszik, szünetel.
  let lastWeather = null;
  let weatherWaiting = false;
  let weatherTimer = null;
  const weatherNeeded = () => showPanel() || cfg.radar_enabled;

  async function pollWeather() {
    clearTimeout(weatherTimer);
    weatherWaiting = false;
    if (!weatherNeeded()) {
      weatherWaiting = true;
      return;
    }
    let next = WEATHER_POLL_MS;
    try {
      const w = await getJSON("/api/weather.json");
      renderWeather(w);
      // Indulás vagy helyszínváltás után a szervernek még nincs adata: hamarosan újra.
      if (!isNum(w.updated)) next = 3000;
    } catch (e) {
      next = 10 * 1000;
    } finally {
      weatherTimer = setTimeout(pollWeather, next);
    }
  }

  function scheduleReload() {
    setTimeout(async () => {
      try {
        const r = await fetch("/healthz", { cache: "no-store" });
        if (r.ok) { location.reload(); return; }
      } catch (e) { /* szerver nem elérhető – később újra */ }
      scheduleReload();
    }, RELOAD_MS);
  }

  // ---------- indulás
  applyLayout();
  setInterval(() => { renderClock(); renderStatus(); }, UI_MS);
  requestDraw();
  pollAircraft();
  pollWeather();
  scheduleReload();
})();
