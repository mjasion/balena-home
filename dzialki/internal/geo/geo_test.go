package geo

import (
	"math"
	"testing"
)

func rect(x, y, w, h float64) Geom {
	return Geom{KindArea, []Part{{Pts: []Point{{x, y}, {x + w, y}, {x + w, y + h}, {x, y + h}, {x, y}}}}}
}

func near(t *testing.T, name string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func rotate(g Geom, a float64) Geom {
	out := Geom{Kind: g.Kind}
	for _, p := range g.Parts {
		q := Part{Hole: p.Hole}
		for _, v := range p.Pts {
			q.Pts = append(q.Pts, Point{v.X*math.Cos(a) - v.Y*math.Sin(a) + 630000, v.X*math.Sin(a) + v.Y*math.Cos(a) + 470000})
		}
		out.Parts = append(out.Parts, q)
	}
	return out
}

func TestAreaHolesAndContains(t *testing.T) {
	g := rect(630000, 470000, 40, 30)
	hole := rect(630010, 470010, 10, 10).Parts[0]
	hole.Hole = true
	g.Parts = append(g.Parts, hole)
	near(t, "area", g.Area(), 1100, 1e-6)
	near(t, "perimeter", g.Perimeter(), 140, 1e-9)
	if g.Contains(Point{630015, 470015}) || !g.Contains(Point{630005, 470005}) {
		t.Error("hole not respected")
	}
	c := g.Centroid()
	near(t, "cx", c.X, 630000+(40*30*20-100*15)/1100.0, 1e-6)
	near(t, "cy", c.Y, 470000+(40*30*15-100*15)/1100.0, 1e-6)
}

func TestDimensionsOfRotatedRectangle(t *testing.T) {
	w, l := rotate(rect(0, 0, 50, 20), 0.6).Dimensions()
	near(t, "width", w, 20, 1e-6)
	near(t, "length", l, 50, 1e-6)
}

func TestDistance(t *testing.T) {
	a := rect(0, 0, 10, 10)
	for name, c := range map[string]struct {
		g Geom
		d float64
	}{
		"apart":    {rect(13, 14, 5, 5), 5},
		"touching": {rect(10, 0, 5, 5), 0},
		"inside":   {rect(2, 2, 1, 1), 0},
		"around":   {rect(-5, -5, 50, 50), 0},
		"crossing": {Geom{KindLine, []Part{{Pts: []Point{{-5, 5}, {15, 5}}}}}, 0},
		"line":     {Geom{KindLine, []Part{{Pts: []Point{{-5, 17}, {15, 17}}}}}, 7},
		"point":    {PointGeom(Point{5, 12}), 2},
	} {
		near(t, name, Distance(a, c.g), c.d, 1e-9)
		near(t, name+" reversed", Distance(c.g, a), c.d, 1e-9)
	}
}

func TestSharedBorder(t *testing.T) {
	a := rotate(rect(0, 0, 10, 10), 0.4)
	near(t, "side", SharedBorder(a, rotate(rect(10, 4, 5, 20), 0.4), 0.05), 6, 1e-6)
	near(t, "corner", SharedBorder(a, rotate(rect(10, 10, 5, 5), 0.4), 0.05), 0, 0.2)
	near(t, "crossing", SharedBorder(a, rotate(rect(5, -5, 1, 30), 0.4), 0.05), 0, 0.5)
}

func TestShareInside(t *testing.T) {
	near(t, "half", ShareInside(rect(0, 0, 10, 10), rect(5, 0, 50, 50)), 0.5, 0.03)
	near(t, "none", ShareInside(rect(0, 0, 10, 10), rect(20, 0, 5, 5)), 0, 0)
	near(t, "thin strip", ShareInside(rect(0, 0, 0.5, 200), rect(-5, 100, 50, 500)), 0.5, 0.03)
}

// A long side that only starts within the tolerance must not count in full.
func TestSharedBorderClips(t *testing.T) {
	b := Geom{KindArea, []Part{{Pts: []Point{{10, 0}, {20, 0}, {20, 100}, {14, 100}, {10, 0}}}}}
	if got := SharedBorder(rect(0, 0, 10, 100), b, 0.2); got > 10 {
		t.Errorf("diverging sides share %.1f m", got)
	}
}

func TestEncodeRoundTrip(t *testing.T) {
	g := rotate(rect(0, 0, 123.45, 67.89), 0.3)
	g.Parts = append(g.Parts, Part{Hole: true, Pts: rect(630001, 470001, 2, 2).Parts[0].Pts})
	h, err := Decode(g.Encode())
	if err != nil || h.Kind != g.Kind || len(h.Parts) != 2 || !h.Parts[1].Hole {
		t.Fatalf("decode: %+v %v", h, err)
	}
	for i := range g.Parts {
		for j, p := range g.Parts[i].Pts {
			near(t, "vertex", dist(p, h.Parts[i].Pts[j]), 0, 0.0072)
		}
	}
	enc := g.Encode()
	for i := range enc {
		if _, err := Decode(enc[:i]); err == nil {
			t.Fatalf("truncated to %d bytes accepted", i)
		}
	}
}

func TestPUWG(t *testing.T) {
	// The central meridian fixes easting; northing there is the meridian arc.
	near(t, "E", FromWGS84(52, 19).X, 500000, 1e-6)
	// Palace of Culture, Warsaw: EPSG:2180 is about (637 4xx, 486 7xx).
	p := FromWGS84(52.2318, 21.0060)
	if math.Abs(p.X-637000) > 1000 || math.Abs(p.Y-486700) > 1000 {
		t.Errorf("Warsaw = %+v", p)
	}
	lat, lon := ToWGS84(p)
	near(t, "lat", lat, 52.2318, 1e-7)
	near(t, "lon", lon, 21.0060, 1e-7)
}
