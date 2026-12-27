// Package geo holds the small amount of planar geometry the service needs.
// Coordinates are metres in EPSG:2180, always X = easting, Y = northing.
package geo

import (
	"encoding/binary"
	"errors"
	"math"
	"slices"
)

type Point struct{ X, Y float64 }

type Kind uint8

const (
	KindPoint Kind = iota + 1
	KindLine
	KindArea
)

// Part is a single point, a polyline or a closed ring. Hole marks interior rings.
type Part struct {
	Hole bool
	Pts  []Point
}

type Geom struct {
	Kind  Kind
	Parts []Part
}

type Box struct{ MinX, MinY, MaxX, MaxY float64 }

func (b Box) Expand(d float64) Box { return Box{b.MinX - d, b.MinY - d, b.MaxX + d, b.MaxY + d} }

func (b Box) Intersects(o Box) bool {
	return b.MinX <= o.MaxX && o.MinX <= b.MaxX && b.MinY <= o.MaxY && o.MinY <= b.MaxY
}

// Distance between two boxes: a lower bound for the distance of what they contain.
func (b Box) Distance(o Box) float64 {
	dx := math.Max(0, math.Max(b.MinX-o.MaxX, o.MinX-b.MaxX))
	dy := math.Max(0, math.Max(b.MinY-o.MaxY, o.MinY-b.MaxY))
	return math.Hypot(dx, dy)
}

func (b Box) Center() Point { return Point{(b.MinX + b.MaxX) / 2, (b.MinY + b.MaxY) / 2} }

func PointGeom(p Point) Geom { return Geom{KindPoint, []Part{{Pts: []Point{p}}}} }

// Empty reports a geometry without a single coordinate.
func (g Geom) Empty() bool {
	for _, p := range g.Parts {
		if len(p.Pts) > 0 {
			return false
		}
	}
	return true
}

func (g Geom) Box() Box {
	b := Box{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	for _, p := range g.Parts {
		for _, q := range p.Pts {
			b.MinX, b.MaxX = math.Min(b.MinX, q.X), math.Max(b.MaxX, q.X)
			b.MinY, b.MaxY = math.Min(b.MinY, q.Y), math.Max(b.MaxY, q.Y)
		}
	}
	return b
}

func ringArea(r []Point) float64 {
	if len(r) < 3 {
		return 0
	}
	o, s := r[0], 0.0 // relative to the first vertex, to keep precision
	for i := 1; i+1 < len(r); i++ {
		s += (r[i].X-o.X)*(r[i+1].Y-o.Y) - (r[i+1].X-o.X)*(r[i].Y-o.Y)
	}
	return math.Abs(s) / 2
}

func (g Geom) Area() float64 {
	if g.Kind != KindArea {
		return 0
	}
	a := 0.0
	for _, p := range g.Parts {
		if p.Hole {
			a -= ringArea(p.Pts)
		} else {
			a += ringArea(p.Pts)
		}
	}
	return math.Max(0, a)
}

// Perimeter is the length of the outer rings only.
func (g Geom) Perimeter() float64 {
	l := 0.0
	for _, p := range g.Parts {
		if p.Hole {
			continue
		}
		for i := 1; i < len(p.Pts); i++ {
			l += dist(p.Pts[i-1], p.Pts[i])
		}
	}
	return l
}

func dist(a, b Point) float64 { return math.Hypot(a.X-b.X, a.Y-b.Y) }

// Contains uses the even-odd rule over all rings, which handles holes and multipolygons.
func (g Geom) Contains(q Point) bool {
	if g.Kind != KindArea {
		return false
	}
	in := false
	for _, p := range g.Parts {
		for i := 1; i < len(p.Pts); i++ {
			a, b := p.Pts[i-1], p.Pts[i]
			if (a.Y > q.Y) != (b.Y > q.Y) && q.X < (b.X-a.X)*(q.Y-a.Y)/(b.Y-a.Y)+a.X {
				in = !in
			}
		}
	}
	return in
}

// Centroid of the outer rings; for lines and points the centre of the box.
func (g Geom) Centroid() Point {
	c := g.Box().Center()
	if g.Kind != KindArea {
		return c
	}
	var sx, sy, sa float64
	for _, p := range g.Parts {
		var x, y, a float64
		for i := 1; i < len(p.Pts); i++ {
			ax, ay := p.Pts[i-1].X-c.X, p.Pts[i-1].Y-c.Y
			bx, by := p.Pts[i].X-c.X, p.Pts[i].Y-c.Y
			k := ax*by - bx*ay
			a, x, y = a+k, x+(ax+bx)*k, y+(ay+by)*k
		}
		if (a < 0) != p.Hole { // normalise orientation: outer +, hole -
			a, x, y = -a, -x, -y
		}
		sa, sx, sy = sa+a, sx+x, sy+y
	}
	if math.Abs(sa) < 1e-6 {
		return c
	}
	return Point{c.X + sx/(3*sa), c.Y + sy/(3*sa)}
}

func pointSegment(p, a, b Point) float64 {
	dx, dy := b.X-a.X, b.Y-a.Y
	l := dx*dx + dy*dy
	if l == 0 {
		return dist(p, a)
	}
	t := math.Max(0, math.Min(1, ((p.X-a.X)*dx+(p.Y-a.Y)*dy)/l))
	return dist(p, Point{a.X + t*dx, a.Y + t*dy})
}

func cross(o, a, b Point) float64 { return (a.X-o.X)*(b.Y-o.Y) - (a.Y-o.Y)*(b.X-o.X) }

func segmentDistance(a, b, c, d Point) float64 {
	d1, d2 := cross(a, b, c), cross(a, b, d)
	d3, d4 := cross(c, d, a), cross(c, d, b)
	if d1*d2 < 0 && d3*d4 < 0 {
		return 0
	}
	return math.Min(math.Min(pointSegment(a, c, d), pointSegment(b, c, d)),
		math.Min(pointSegment(c, a, b), pointSegment(d, a, b)))
}

func segments(p Part, f func(a, b Point)) {
	if len(p.Pts) == 1 {
		f(p.Pts[0], p.Pts[0])
	}
	for i := 1; i < len(p.Pts); i++ {
		f(p.Pts[i-1], p.Pts[i])
	}
}

func segBox(a, b Point) Box {
	return Box{math.Min(a.X, b.X), math.Min(a.Y, b.Y), math.Max(a.X, b.X), math.Max(a.Y, b.Y)}
}

// Distance between two geometries; 0 when they touch, cross or one contains the other.
func Distance(g, h Geom) float64 {
	if g.Empty() || h.Empty() {
		return math.Inf(1)
	}
	for _, p := range h.Parts {
		if len(p.Pts) > 0 && g.Contains(p.Pts[0]) {
			return 0
		}
	}
	for _, p := range g.Parts {
		if len(p.Pts) > 0 && h.Contains(p.Pts[0]) {
			return 0
		}
	}
	best, gb := math.Inf(1), g.Box()
	for _, hp := range h.Parts {
		segments(hp, func(c, d Point) {
			cd := segBox(c, d)
			if best == 0 || cd.Distance(gb) >= best {
				return
			}
			for _, gp := range g.Parts {
				segments(gp, func(a, b Point) {
					if segBox(a, b).Distance(cd) < best {
						best = math.Min(best, segmentDistance(a, b, c, d))
					}
				})
			}
		})
	}
	return best
}

// SharedBorder is the length of g's border that runs along h's border within tol metres.
func SharedBorder(g, h Geom, tol float64) float64 {
	total := 0.0
	for _, gp := range g.Parts {
		segments(gp, func(a, b Point) {
			l := dist(a, b)
			if l == 0 {
				return
			}
			ux, uy, ab := (b.X-a.X)/l, (b.Y-a.Y)/l, segBox(a, b).Expand(tol)
			var iv [][2]float64
			for _, hp := range h.Parts {
				segments(hp, func(c, d Point) {
					if !ab.Intersects(segBox(c, d)) {
						return
					}
					t0, n0 := (c.X-a.X)*ux+(c.Y-a.Y)*uy, (c.Y-a.Y)*ux-(c.X-a.X)*uy
					t1, n1 := (d.X-a.X)*ux+(d.Y-a.Y)*uy, (d.Y-a.Y)*ux-(d.X-a.X)*uy
					if t0 > t1 {
						t0, t1, n0, n1 = t1, t0, n1, n0
					}
					lo, hi := math.Max(0, t0), math.Min(l, t1)
					if hi-lo < 1e-6 {
						return
					}
					// Keep only the part of the line that stays within tol.
					if slope := (n1 - n0) / (t1 - t0); math.Abs(slope) > 1e-12 {
						x, y := t0+(-tol-n0)/slope, t0+(tol-n0)/slope
						lo, hi = math.Max(lo, math.Min(x, y)), math.Min(hi, math.Max(x, y))
					} else if math.Abs(n0) > tol {
						return
					}
					if hi > lo {
						iv = append(iv, [2]float64{lo, hi})
					}
				})
			}
			slices.SortFunc(iv, func(x, y [2]float64) int {
				if x[0] < y[0] {
					return -1
				}
				return 1
			})
			end := 0.0
			for _, i := range iv {
				if lo := math.Max(end, i[0]); i[1] > lo {
					total += i[1] - lo
					end = i[1]
				}
			}
		})
	}
	return total
}

// ShareInside estimates which fraction of area g lies inside h by sampling a grid.
// The grid gets denser for shapes that fill little of their box, such as long
// diagonal strips. It returns -1 when even the densest one misses g.
func ShareInside(g, h Geom) float64 {
	if !g.Box().Intersects(h.Box()) {
		return 0
	}
	in, all := 0, 0
	for n := 32; n <= 512 && all < 50; n *= 4 {
		in, all = sample(g, h, n)
	}
	if all == 0 {
		return -1
	}
	return float64(in) / float64(all)
}

func sample(g, h Geom, n int) (in, all int) {
	b, k := g.Box(), float64(n)
	for i := range n {
		for j := range n {
			q := Point{b.MinX + (b.MaxX-b.MinX)*(float64(i)+.5)/k, b.MinY + (b.MaxY-b.MinY)*(float64(j)+.5)/k}
			if g.Contains(q) {
				all++
				if h.Contains(q) {
					in++
				}
			}
		}
	}
	return in, all
}

// Dimensions returns the sides of the smallest rectangle (any rotation) around g.
func (g Geom) Dimensions() (width, length float64) {
	var pts []Point
	for _, p := range g.Parts {
		pts = append(pts, p.Pts...)
	}
	h := hull(pts)
	if len(h) < 2 {
		return 0, 0
	}
	best := math.Inf(1)
	for i := range h {
		a, b := h[i], h[(i+1)%len(h)]
		l := dist(a, b)
		if l == 0 {
			continue
		}
		ux, uy := (b.X-a.X)/l, (b.Y-a.Y)/l
		t0, t1, n0, n1 := math.Inf(1), math.Inf(-1), math.Inf(1), math.Inf(-1)
		for _, p := range h {
			t, n := (p.X-a.X)*ux+(p.Y-a.Y)*uy, (p.Y-a.Y)*ux-(p.X-a.X)*uy
			t0, t1, n0, n1 = math.Min(t0, t), math.Max(t1, t), math.Min(n0, n), math.Max(n1, n)
		}
		if s := (t1 - t0) * (n1 - n0); s < best {
			best, width, length = s, math.Min(t1-t0, n1-n0), math.Max(t1-t0, n1-n0)
		}
	}
	return width, length
}

func hull(p []Point) []Point {
	p = slices.Clone(p)
	slices.SortFunc(p, func(a, b Point) int {
		if a.X < b.X || a.X == b.X && a.Y < b.Y {
			return -1
		}
		if a == b {
			return 0
		}
		return 1
	})
	p = slices.Compact(p)
	if len(p) < 3 {
		return p
	}
	var h []Point
	for pass := range 2 {
		base := len(h)
		for i := range p {
			q := p[i]
			if pass == 1 {
				q = p[len(p)-1-i]
			}
			for len(h) >= base+2 && cross(h[len(h)-2], h[len(h)-1], q) <= 0 {
				h = h[:len(h)-1]
			}
			h = append(h, q)
		}
		h = h[:len(h)-1]
	}
	return h
}

// Encode stores the geometry as centimetre deltas: about 5 bytes per vertex.
func (g Geom) Encode() []byte {
	b := binary.AppendUvarint([]byte{byte(g.Kind)}, uint64(len(g.Parts)))
	var px, py int64
	for _, p := range g.Parts {
		n := uint64(len(p.Pts)) << 1
		if p.Hole {
			n |= 1
		}
		b = binary.AppendUvarint(b, n)
		for _, q := range p.Pts {
			x, y := int64(math.Round(q.X*100)), int64(math.Round(q.Y*100))
			b = binary.AppendVarint(binary.AppendVarint(b, x-px), y-py)
			px, py = x, y
		}
	}
	return b
}

var errCorrupt = errors.New("uszkodzona geometria w bazie")

func Decode(b []byte) (Geom, error) {
	if len(b) < 2 || b[0] < byte(KindPoint) || b[0] > byte(KindArea) {
		return Geom{}, errCorrupt
	}
	g := Geom{Kind: Kind(b[0])}
	b = b[1:]
	ok := true
	uv := func() uint64 {
		v, n := binary.Uvarint(b)
		if n <= 0 {
			ok = false
			return 0
		}
		b = b[n:]
		return v
	}
	sv := func() int64 {
		v, n := binary.Varint(b)
		if n <= 0 {
			ok = false
			return 0
		}
		b = b[n:]
		return v
	}
	var x, y int64
	for parts := uv(); parts > 0 && ok; parts-- {
		n := uv()
		if n>>1 > uint64(len(b)) {
			return Geom{}, errCorrupt
		}
		p := Part{Hole: n&1 == 1, Pts: make([]Point, 0, n>>1)}
		for range n >> 1 {
			x += sv()
			y += sv()
			p.Pts = append(p.Pts, Point{float64(x) / 100, float64(y) / 100})
		}
		g.Parts = append(g.Parts, p)
	}
	if !ok {
		return Geom{}, errCorrupt
	}
	return g, nil
}
