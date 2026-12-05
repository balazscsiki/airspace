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
  const LAYER_KEY = "airspace.layer";
  const layers = cfg.layers || [];
  map.createPane("labels");
  map.getPane("labels").style.zIndex = 350;        // a csempék (200) és a radar fölött, a körök (400) alatt
  map.getPane("labels").style.pointerEvents = "none";

  let baseLayer = null;
  let labelsLayer = null;
  let currentLayer = null;

  function storedLayer() {
    try { return localStorage.getItem(LAYER_KEY); } catch (e) { return null; }
  }

  function setLayer(id, remember) {
    const def = layers.find((l) => l.id === id) || layers.find((l) => l.id === cfg.default_layer) || layers[0];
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
    if (remember) {
      try { localStorage.setItem(LAYER_KEY, def.id); } catch (e) { /* privát mód: nem baj */ }
    }
    renderLayerMenu();
  }

  if (CENTER) {
    const ringStyle = { color: "#7d8fa3", opacity: 0.6, weight: 1, fill: false, dashArray: "4 6", interactive: false };
    [cfg.radius_km / 2, cfg.radius_km].forEach((km) => {
      L.circle(CENTER, Object.assign({ radius: km * 1000 }, ringStyle)).addTo(map);
    });
    L.circleMarker(CENTER, {
      radius: 4, color: "#ffffff", weight: 2, fillColor: "#e5484d", fillOpacity: 1, interactive: false,
    }).addTo(map);
  }

  // ---------- radar réteg (RainViewer, free tier: max zoom 7 → felskálázzuk)
  let radarLayer = null;
  let radarPath = null;
  let radarOn = true;

  function syncRadar() {
    if (!radarLayer) return;
    const has = map.hasLayer(radarLayer);
    if (radarOn && !has) radarLayer.addTo(map);
    if (!radarOn && has) map.removeLayer(radarLayer);
  }

  function updateRadar(radar) {
    if (!radar || !radar.host || !radar.path || radar.path === radarPath) return;
    radarPath = radar.path;
    const url = `${radar.host}${radar.path}/256/{z}/{x}/{y}/2/1_1.png`;
    if (radarLayer) {
      radarLayer.setUrl(url);
    } else {
      radarLayer = L.tileLayer(url, {
        opacity: 0.45,
        maxNativeZoom: 7,
        maxZoom: cfg.tile_max_zoom,
        zIndex: 5,
        attribution: 'Weather data by <a href="https://www.rainviewer.com/">RainViewer</a>',
      });
    }
    syncRadar();
  }

  // ---------- vezérlők (térkép, radar, beállítások, fényerő; a ⌂ csak elmozdított térképnél)
  let homeBtn = null;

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
      if (layers.length > 1) {
        const maps = L.DomUtil.create("button", "ft-btn", box);
        maps.textContent = "Térkép";
        L.DomEvent.on(maps, "click", openLayerMenu);
      }
      if (cfg.radar_enabled) {
        const radar = L.DomUtil.create("button", "ft-btn active", box);
        radar.textContent = "Radar";
        L.DomEvent.on(radar, "click", () => {
          radarOn = !radarOn;
          radar.classList.toggle("active", radarOn);
          syncRadar();
        });
      }
      if (cfg.settings_editable) {
        const gear = L.DomUtil.create("button", "ft-btn ft-icon", box);
        gear.textContent = "⚙";
        gear.title = "Beállítások";
        L.DomEvent.on(gear, "click", () => openSettings());
      }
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

  // ---------- térképválasztó
  const mapsBox = $("maps");
  let mapsCloseTimer = null;

  function renderLayerMenu() {
    const list = $("map-list");
    list.replaceChildren();
    for (const l of layers) {
      const b = el("button", l.id === currentLayer ? "active" : "", l.name);
      b.addEventListener("click", () => {
        setLayer(l.id, true);
        closeLayerMenu();
      });
      list.appendChild(b);
    }
  }

  function openLayerMenu() {
    renderLayerMenu();
    mapsBox.classList.remove("hidden");
    clearTimeout(mapsCloseTimer);
    mapsCloseTimer = setTimeout(closeLayerMenu, 20000);
  }

  function closeLayerMenu() {
    clearTimeout(mapsCloseTimer);
    mapsBox.classList.add("hidden");
  }

  mapsBox.addEventListener("click", (e) => { if (e.target === mapsBox) closeLayerMenu(); });
  setLayer(storedLayer() || cfg.default_layer, false);

  // ---------- beállítások (⚙): helyszín, sugár, METAR, váltási idő, radar – a szerveren tárolódik
  const settingsBox = $("settings");
  const sForm = $("settings-form");
  const sField = (id) => $("s-" + id);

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

  async function openSettings() {
    settingsMessage("");
    settingsBox.classList.remove("hidden");
    // Első indításkor (nincs helyszín) nem lehet bezárni: előbb meg kell adni.
    $("s-cancel").classList.toggle("hidden", !cfg.has_center);
    $("s-geo").classList.toggle("hidden", !(navigator.geolocation && window.isSecureContext));
    try {
      const st = await getJSON("/api/settings");
      fillSettings(st.values);
      $("s-reset").classList.toggle("hidden", !st.customized);
      if (!cfg.has_center) settingsMessage("Add meg a figyelt terület közepét – erre nincs alapérték.");
    } catch (e) {
      settingsMessage("A beállítások nem tölthetők be: " + e.message, true);
    }
  }

  function closeSettings() {
    if (!cfg.has_center) return;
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

  sForm.addEventListener("submit", async (e) => {
    e.preventDefault();
    let values;
    try {
      values = readSettingsForm();
    } catch (err) {
      settingsMessage(err.message, true);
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
  }

  function resumeRotation() {
    rot.mode = "auto";
    advance();
  }

  function rotationTick() {
    const now = Date.now();
    const selectedGone = !selectedHex || !planes.has(selectedHex);
    if (rot.mode === "hold" && (selectedGone || now >= rot.until)) {
      rot.mode = "auto";
      rot.nextAt = now;
    }
    if (rot.mode === "auto" && (now >= rot.nextAt || selectedGone)) advance();
    renderProgress(now);
  }
  setInterval(rotationTick, 250);

  function onTap(hex) {
    lastInteraction = Date.now();
    if (!hex) {
      if (rot.mode === "hold") resumeRotation(); // üres helyre koppintás: vissza az automatára
      return;
    }
    if (hex === selectedHex && rot.mode === "hold") resumeRotation();
    else holdOn(hex);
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
  }
  map.on("resize", resizeCanvas);
  resizeCanvas();

  // Repülő sziluett, orral felfelé (0° = észak), ~22 px magas
  const PLANE_PATH = new Path2D(
    "M0,-11 L2,-4 L10,2 L10,4 L2,1 L1.5,7 L4,9.5 L4,11 L0,10 L-4,11 L-4,9.5 L-1.5,7 L-2,1 L-10,4 L-10,2 L-2,-4 Z"
  );

  let lastScreen = [];

  function drawPlane(x, y, a, selected) {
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
      ctx.arc(0, 0, 15, 0, Math.PI * 2);
      ctx.strokeStyle = rot.mode === "hold" ? "#4fc3f7" : "#ffffff";
      ctx.lineWidth = 2;
      ctx.stroke();
    }
    ctx.rotate(((isNum(a.track) ? a.track : 0) * Math.PI) / 180);
    ctx.fillStyle = altColor(a);
    ctx.strokeStyle = "rgba(0,0,0,0.75)";
    ctx.lineWidth = 1;
    ctx.fill(PLANE_PATH);
    ctx.stroke(PLANE_PATH);
    ctx.restore();

    ctx.font = "11px 'DejaVu Sans', sans-serif";
    ctx.lineWidth = 3;
    ctx.strokeStyle = "rgba(0,0,0,0.85)";
    ctx.fillStyle = "#e6edf3";
    const name = label(a);
    ctx.strokeText(name, x + 13, y - 2);
    ctx.fillText(name, x + 13, y - 2);
    const alt = fmtAlt(a);
    if (alt !== "–") {
      ctx.fillStyle = "#9fb0c0";
      ctx.strokeText(alt, x + 13, y + 11);
      ctx.fillText(alt, x + 13, y + 11);
    }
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
    for (const [hex, p] of planes) {
      const cur = currentPos(p, nowMs);
      const c = map.latLngToContainerPoint([cur.lat, cur.lon]);
      if (c.x < -60 || c.y < -60 || c.x > size.x + 60 || c.y > size.y + 60) continue;
      screen.push({ hex, x: c.x, y: c.y });
      if (hex === selectedHex) selected = { x: c.x, y: c.y, a: p.data };
      else drawPlane(c.x, c.y, p.data, false);
    }
    if (selected) drawPlane(selected.x, selected.y, selected.a, true); // a kijelölt legyen felül
    lastScreen = screen;
  }

  let lastFrame = 0;
  function frame(ts) {
    requestAnimationFrame(frame);
    if (ts - lastFrame < FRAME_MS) return;
    lastFrame = ts;
    draw(ts);
  }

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
    const list = $("aircraft-list");
    list.replaceChildren();
    const arr = Array.from(planes.values(), (p) => p.data)
      .sort((a, b) => a.dist_nm - b.dist_nm)
      .slice(0, cfg.list_size);

    for (const a of arr) {
      const li = el("li", a.hex === selectedHex ? "sel" : "");
      const sw = el("span", "swatch");
      sw.style.background = altColor(a);
      const cs = el("span", "cs", label(a));
      if (a.type) cs.appendChild(el("small", null, a.type));
      li.append(sw, cs, el("span", "al", fmtAlt(a)), el("span", "di", nf0.format(a.dist_nm * NM_TO_KM) + " km"));
      li.addEventListener("click", () => onTap(a.hex));
      list.appendChild(li);
    }
    $("count").textContent = planes.size ? `(${planes.size})` : "";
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

    const typeText = ac && (ac.manufacturer || ac.type)
      ? [ac.manufacturer, ac.type].filter(Boolean).join(" ")
      : a.type || "–";
    const rows = [
      ["Típus", typeText, true],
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
    const bar = $("f-progress");
    const mode = $("f-mode");
    let frac;
    if (rot.mode === "hold") {
      const left = Math.max(0, rot.until - now);
      frac = left / cfg.hold_ms;
      mode.textContent = `rögzítve · ${Math.ceil(left / 1000)} mp`;
      mode.className = "mode hold";
    } else {
      frac = 1 - Math.max(0, rot.nextAt - now) / cfg.rotate_ms;
      mode.textContent = "automatikus";
      mode.className = "mode";
    }
    bar.style.transform = `scaleX(${Math.min(1, Math.max(0, frac)).toFixed(3)})`;
  }

  function renderWeather(w) {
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
    updateRadar(w.radar);
  }

  function renderClock() {
    const d = new Date();
    $("time").textContent = d.toLocaleTimeString("hu-HU", { hour: "2-digit", minute: "2-digit" });
    $("date").textContent = d.toLocaleDateString("hu-HU", { weekday: "long", month: "long", day: "numeric" });
  }

  function renderStatus() {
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
      setTimeout(pollAircraft, cfg.aircraft_poll_ms);
    }
  }

  async function pollWeather() {
    let next = 60 * 1000;
    try {
      const w = await getJSON("/api/weather.json");
      renderWeather(w);
      // Indulás vagy helyszínváltás után a szervernek még nincs adata: hamarosan újra.
      if (!isNum(w.updated)) next = 3000;
    } catch (e) {
      next = 10 * 1000;
    } finally {
      setTimeout(pollWeather, next);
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
  renderClock();
  setInterval(() => { renderClock(); renderStatus(); }, 1000);
  requestAnimationFrame(frame);
  pollAircraft();
  pollWeather();
  scheduleReload();
})();
