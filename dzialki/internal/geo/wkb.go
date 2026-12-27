package geo

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// FromGeoPackage decodes a GeoPackage geometry blob (header + WKB), ignoring Z and M.
func FromGeoPackage(b []byte) (Geom, error) {
	if len(b) < 8 || b[0] != 'G' || b[1] != 'P' {
		return Geom{}, errors.New("to nie jest geometria GeoPackage")
	}
	env := []int{0, 32, 48, 48, 64}
	i := int(b[3]>>1) & 7
	if i >= len(env) || len(b) < 8+env[i] {
		return Geom{}, errors.New("zły nagłówek geometrii GeoPackage")
	}
	r := &wkb{b: b[8+env[i]:]}
	var g Geom
	r.geom(&g, 0)
	if r.err != nil {
		return Geom{}, r.err
	}
	return g, nil
}

type wkb struct {
	b   []byte
	o   binary.ByteOrder
	err error
}

func (r *wkb) u32() uint32 {
	if len(r.b) < 4 {
		r.err, r.b = errors.New("ucięta geometria WKB"), nil
		return 0
	}
	v := r.o.Uint32(r.b)
	r.b = r.b[4:]
	return v
}

func (r *wkb) points(n, dims int) []Point {
	if n < 0 || n > len(r.b)/(8*dims) {
		r.err = errors.New("ucięta geometria WKB")
		return nil
	}
	p := make([]Point, n)
	for i := range p {
		p[i] = Point{math.Float64frombits(r.o.Uint64(r.b)), math.Float64frombits(r.o.Uint64(r.b[8:]))}
		r.b = r.b[8*dims:]
	}
	return p
}

func (r *wkb) geom(g *Geom, depth int) {
	if len(r.b) < 5 || depth > 3 {
		r.err = errors.New("ucięta geometria WKB")
		return
	}
	r.o = binary.BigEndian
	if r.b[0] == 1 {
		r.o = binary.LittleEndian
	}
	r.b = r.b[1:]
	t := r.u32()
	dims := 2
	if t&0x80000000 != 0 {
		dims++
	}
	if t&0x40000000 != 0 {
		dims++
	}
	t &= 0x0fffffff
	switch t / 1000 {
	case 1, 2:
		dims = 3
	case 3:
		dims = 4
	}
	switch t % 1000 {
	case 1:
		g.Kind = KindPoint
		g.Parts = append(g.Parts, Part{Pts: r.points(1, dims)})
	case 2:
		g.Kind = KindLine
		g.Parts = append(g.Parts, Part{Pts: r.points(int(r.u32()), dims)})
	case 3:
		g.Kind = KindArea
		for i, n := 0, int(r.u32()); i < n && r.err == nil; i++ {
			g.Parts = append(g.Parts, Part{Hole: i > 0, Pts: r.points(int(r.u32()), dims)})
		}
	case 4, 5, 6, 7:
		for n := int(r.u32()); n > 0 && r.err == nil; n-- {
			r.geom(g, depth+1)
		}
	default:
		r.err = fmt.Errorf("nieobsługiwany typ geometrii WKB %d", t)
	}
}
