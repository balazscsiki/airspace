package main

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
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
