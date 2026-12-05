package main

import "math"

const earthRadiusNM = 3440.065

// distanceNM – két pont távolsága tengeri mérföldben (haversine).
func distanceNM(lat1, lon1, lat2, lon2 float64) float64 {
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dp := p2 - p1
	dl := (lon2 - lon1) * math.Pi / 180
	a := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	return 2 * earthRadiusNM * math.Asin(math.Sqrt(a))
}

// lonLatToTile – WGS84 koordináta → slippy map csempe (x, y).
func lonLatToTile(lon, lat float64, zoom int) (int, int) {
	n := math.Exp2(float64(zoom))
	x := int((lon + 180) / 360 * n)
	latR := lat * math.Pi / 180
	y := int((1 - math.Asinh(math.Tan(latR))/math.Pi) / 2 * n)
	clamp := func(v int) int { return max(0, min(int(n)-1, v)) }
	return clamp(x), clamp(y)
}

func round(v float64, decimals int) float64 {
	p := math.Pow(10, float64(decimals))
	return math.Round(v*p) / p
}
