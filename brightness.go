package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	errNoBacklight  = errors.New("Nincs háttérvilágítás-vezérlő")
	errNoPermission = errors.New("Nincs írási jog – fut a setup udev szabálya?")
)

type Backlight struct{ dir string }

func (b Backlight) device() (string, error) {
	entries, err := os.ReadDir(b.dir)
	if err != nil {
		return "", errNoBacklight
	}
	var names []string
	for _, e := range entries {
		if fileExists(filepath.Join(b.dir, e.Name(), "max_brightness")) {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return "", errNoBacklight
	}
	sort.Strings(names)
	return filepath.Join(b.dir, names[0]), nil
}

func readInt(path string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(b)))
}

// Percent – az aktuális fényerő százalékban.
func (b Backlight) Percent() (int, error) {
	dev, err := b.device()
	if err != nil {
		return 0, err
	}
	maxV, err := readInt(filepath.Join(dev, "max_brightness"))
	if err != nil || maxV <= 0 {
		return 0, errNoBacklight
	}
	cur, err := readInt(filepath.Join(dev, "actual_brightness"))
	if err != nil {
		if cur, err = readInt(filepath.Join(dev, "brightness")); err != nil {
			return 0, err
		}
	}
	return (cur*100 + maxV/2) / maxV, nil
}

// Set – fényerő beállítása (a minimumnál sötétebbre nem engedi).
func (b Backlight) Set(percent, minPercent int) error {
	dev, err := b.device()
	if err != nil {
		return err
	}
	maxV, err := readInt(filepath.Join(dev, "max_brightness"))
	if err != nil || maxV <= 0 {
		return errNoBacklight
	}
	percent = max(minPercent, min(100, percent))
	value := (maxV*percent + 50) / 100
	if err := os.WriteFile(filepath.Join(dev, "brightness"), []byte(strconv.Itoa(value)), 0); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return errNoPermission
		}
		return err
	}
	return nil
}

// ---------- automatikus fényerő a napállás szerint
//
// Fényérzékelő nélküli eszközre (pl. a HP Stream 7-en nincs): a figyelt terület közepén a Nap magasságából
// számol. A Nap a látóhatár alatt 6°-nál mélyebben (polgári szürkület vége) → éjszakai érték, 10° fölött →
// nappali érték, a kettő között lágy átmenet. Az állapot (be/ki, a két érték) külön fájlban marad meg.

const (
	autoNightElev = -6.0
	autoDayElev   = 10.0
)

type AutoBrightness struct {
	Auto  bool `json:"auto"`
	Day   int  `json:"day"`
	Night int  `json:"night"`
}

type BrightnessAuto struct {
	cfg       *Config
	backlight Backlight
	file      string
	mu        sync.Mutex
	state     AutoBrightness
	last      int // a legutóbb automatikusan beállított érték (-1: még semmi)
}

func NewBrightnessAuto(cfg *Config, b Backlight) *BrightnessAuto {
	a := &BrightnessAuto{cfg: cfg, backlight: b, file: cfg.BrightnessFile, last: -1,
		state: AutoBrightness{Day: 80, Night: 15}}
	if data, err := os.ReadFile(a.file); err == nil {
		var s AutoBrightness
		if json.Unmarshal(data, &s) == nil {
			a.state = a.clamp(s)
		}
	}
	return a
}

func (a *BrightnessAuto) clamp(s AutoBrightness) AutoBrightness {
	s.Day = max(a.cfg.MinBrightness, min(100, s.Day))
	s.Night = max(a.cfg.MinBrightness, min(100, s.Night))
	return s
}

func (a *BrightnessAuto) Get() AutoBrightness {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state
}

// Set – új beállítás mentése; bekapcsolt automatikánál azonnal alkalmazza.
func (a *BrightnessAuto) Set(s AutoBrightness) (AutoBrightness, error) {
	s = a.clamp(s)
	a.mu.Lock()
	a.state = s
	a.last = -1
	a.mu.Unlock()
	data, _ := json.MarshalIndent(s, "", "  ")
	if err := os.MkdirAll(filepath.Dir(a.file), 0o755); err != nil {
		return s, err
	}
	if err := atomicWrite(a.file, data); err != nil {
		return s, err
	}
	return s, a.apply(time.Now())
}

// Target – a napálláshoz tartozó fényerő. Középpont nélkül a nappali érték.
func (a *BrightnessAuto) Target(now time.Time) int {
	s := a.Get()
	v := a.cfg.Live.Get()
	if !v.HasCenter {
		return s.Day
	}
	f := smoothstep(sunElevation(v.CenterLat, v.CenterLon, now), autoNightElev, autoDayElev)
	return int(math.Round(float64(s.Night) + f*float64(s.Day-s.Night)))
}

// apply – bekapcsolt automatikánál beállítja a célértéket. Csak akkor ír, ha a cél megváltozott: így a kézi
// állítás (csúszka) megmarad, amíg a napállás tovább nem viszi.
func (a *BrightnessAuto) apply(now time.Time) error {
	if !a.Get().Auto {
		return nil
	}
	target := a.Target(now)
	a.mu.Lock()
	same := target == a.last
	a.mu.Unlock()
	if same {
		return nil
	}
	if err := a.backlight.Set(target, a.cfg.MinBrightness); err != nil {
		return err
	}
	a.mu.Lock()
	a.last = target
	a.mu.Unlock()
	return nil
}

// Run – percenkénti igazítás.
func (a *BrightnessAuto) Run(ctx context.Context) {
	for {
		if err := a.apply(time.Now()); err != nil {
			log.Printf("automatikus fényerő: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}
