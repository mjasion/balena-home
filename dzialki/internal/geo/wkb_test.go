package geo

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestFromGeoPackage(t *testing.T) {
	build := func(o binary.ByteOrder, flags byte, envelope int, vals ...any) []byte {
		b := bytes.NewBuffer([]byte{'G', 'P', 0, flags, 0, 0, 0, 0})
		b.Write(make([]byte, envelope))
		for _, v := range vals {
			binary.Write(b, o, v)
		}
		return b.Bytes()
	}
	le, be := binary.LittleEndian, binary.BigEndian
	const L, B = byte(1), byte(0)
	u := func(v int) uint32 { return uint32(v) }
	line := []float64{1, 2, 4, 6}
	for name, c := range map[string]struct {
		b    []byte
		kind Kind
		n    int
	}{
		"point":           {build(le, 1, 0, L, u(1), []float64{3, 4}), KindPoint, 1},
		"line, big end.":  {build(be, 0, 0, B, u(2), u(2), line), KindLine, 1},
		"line, envelope":  {build(le, 3, 32, L, u(2), u(2), line), KindLine, 1},
		"line Z (ISO)":    {build(le, 1, 0, L, u(1002), u(2), []float64{1, 2, 9, 4, 6, 9}), KindLine, 1},
		"line ZM (ISO)":   {build(le, 1, 0, L, u(3002), u(2), []float64{1, 2, 9, 9, 4, 6, 9, 9}), KindLine, 1},
		"multi line":      {build(le, 1, 0, L, u(5), u(2), L, u(2), u(2), line, L, u(2), u(2), line), KindLine, 2},
		"area with hole":  {build(le, 1, 0, L, u(3), u(2), u(4), []float64{0, 0, 9, 0, 9, 9, 0, 0}, u(4), []float64{5, 1, 6, 1, 6, 2, 5, 1}), KindArea, 2},
		"multi area, one": {build(le, 1, 0, L, u(6), u(1), L, u(3), u(1), u(4), []float64{0, 0, 9, 0, 9, 9, 0, 0}), KindArea, 1},
	} {
		g, err := FromGeoPackage(c.b)
		if err != nil || g.Kind != c.kind || len(g.Parts) != c.n {
			t.Errorf("%s: %+v %v", name, g, err)
			continue
		}
		if c.kind == KindLine && (g.Parts[0].Pts[1] != Point{4, 6}) {
			t.Errorf("%s: %+v", name, g)
		}
		if c.n == 2 && c.kind == KindArea && !g.Parts[1].Hole {
			t.Errorf("%s: second ring is not a hole", name)
		}
		for i := range c.b { // cut anywhere: an error, never a panic
			if _, err := FromGeoPackage(c.b[:i]); err == nil {
				t.Errorf("%s cut to %d bytes accepted", name, i)
				break
			}
		}
	}
	if _, err := FromGeoPackage(build(le, 1, 0, L, u(2), uint32(1<<31), line)); err == nil {
		t.Error("absurd point count accepted")
	}
}
