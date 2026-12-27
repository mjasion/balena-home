package geo

import "math"

// PUWG 1992 (EPSG:2180): transverse Mercator on GRS80, computed with Krüger series.
const (
	k0     = 0.9993
	lon0   = 19 * math.Pi / 180
	falseE = 500000.0
	falseN = -5300000.0
	axis   = 6378137.0
	flat   = 1 / 298.257222101
	third  = flat / (2 - flat)
)

var (
	radius = axis / (1 + third) * (1 + third*third/4 + third*third*third*third/64)
	alpha  = [3]float64{third/2 - 2*third*third/3 + 5*third*third*third/16,
		13*third*third/48 - 3*third*third*third/5, 61 * third * third * third / 240}
	beta = [3]float64{third/2 - 2*third*third/3 + 37*third*third*third/96,
		third*third/48 + third*third*third/15, 17 * third * third * third / 480}
	delta = [3]float64{2*third - 2*third*third/3 - 2*third*third*third,
		7*third*third/3 - 8*third*third*third/5, 56 * third * third * third / 15}
)

// FromWGS84 converts degrees to EPSG:2180.
func FromWGS84(lat, lon float64) Point {
	phi, lam := lat*math.Pi/180, lon*math.Pi/180-lon0
	s := 2 * math.Sqrt(third) / (1 + third)
	t := math.Sinh(math.Atanh(math.Sin(phi)) - s*math.Atanh(s*math.Sin(phi)))
	xi, eta := math.Atan2(t, math.Cos(lam)), math.Atanh(math.Sin(lam)/math.Sqrt(1+t*t))
	x, y := xi, eta
	for i, a := range alpha {
		k := 2 * float64(i+1)
		x += a * math.Sin(k*xi) * math.Cosh(k*eta)
		y += a * math.Cos(k*xi) * math.Sinh(k*eta)
	}
	return Point{falseE + k0*radius*y, falseN + k0*radius*x}
}

// ToWGS84 converts EPSG:2180 to degrees.
func ToWGS84(p Point) (lat, lon float64) {
	xi, eta := (p.Y-falseN)/(k0*radius), (p.X-falseE)/(k0*radius)
	x, y := xi, eta
	for i, b := range beta {
		k := 2 * float64(i+1)
		x -= b * math.Sin(k*xi) * math.Cosh(k*eta)
		y -= b * math.Cos(k*xi) * math.Sinh(k*eta)
	}
	chi := math.Asin(math.Sin(x) / math.Cosh(y))
	phi := chi
	for i, d := range delta {
		phi += d * math.Sin(2*float64(i+1)*chi)
	}
	return phi * 180 / math.Pi, (lon0 + math.Atan2(math.Sinh(y), math.Cos(x))) * 180 / math.Pi
}
