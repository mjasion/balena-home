// Package atrapa is a small stand-in for Geoportal used by tests. All parcels,
// prices and names in it are invented. It copies the quirks of the real services:
// 1000 objects per response, "unknown" totals for full and empty pages, and
// price records that are counted but never delivered.
package atrapa

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/binary"
	"fmt"
	"html"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const pageLimit = 1000

type Box struct{ X0, Y0, X1, Y1 float64 }

type Object struct {
	Box    Box
	Hidden bool // counted, never delivered
	Props  map[string]string
}

type Fake struct {
	URL string
	mu  sync.Mutex
	// layers: "egib/dzialki", "egib/budynki", "rcn/dzialki", "rcn/budynki", "rcn/lokale"
	data  map[string][]Object
	hook  func(w http.ResponseWriter, path string, q url.Values) bool
	bdot  []byte
	Pages int
}

const County = "1418"

// Parcel identifiers in the invented village.
const (
	Main      = "141804_4.0016.12/3" // 40 x 100 m, a house on it, road to the south
	East      = "141804_4.0016.12/4" // shares a 100 m border with Main
	Corner    = "141804_4.0016.12/5" // touches Main in one point
	Road      = "141804_4.0016.99"
	WithSheet = "141801_1.0001.AR_1.12"
	Dense     = 1100 // tiny parcels in one tile
	Parcels   = 5 + Dense
)

func parcel(id, commune, precinct, classes string, b Box) Object {
	return Object{Box: b, Props: map[string]string{"ID_DZIALKI": id, "NUMER_DZIALKI": id[strings.LastIndex(id, ".")+1:], "NAZWA_GMINY": commune, "NAZWA_OBREBU": precinct,
		"POLE_EWIDENYJNE": strconv.FormatFloat((b.X1-b.X0)*(b.Y1-b.Y0)/10000, 'f', 4, 64), "KLASOUZYTKI_EGIB": classes, "GRUPA_REJESTROWA": "7", "DATA": "2026-11-05"}}
}

func price(gid int, b Box, more map[string]string) Object {
	date := time.Now().AddDate(0, -6, 0).Format(time.DateOnly)
	p := map[string]string{"gid": strconv.Itoa(gid), "TERYT": County, "TRAN_LOKALNY_ID_IIP": "t" + strconv.Itoa(gid), "TRAN_RODZAJ_TRANS": "wolnyRynek", "DOK_DATA": date,
		"NIER_UDZIAL": "1/1", "NIER_RODZAJ": "nieruchomoscGruntowaNiezabudowana",
		"TRAN_SPRZEDAJACY": "Sprzedawca Tajny", "TRAN_KUPUJACY": "Kupiec Tajny", "DOK_TWORCA": "Notariusz Tajny", "NIER_OPIS": "opis Tajny"}
	for k, v := range more {
		p[k] = v
	}
	return Object{Box: b, Props: p}
}

func New(t testing.TB) *Fake {
	f := &Fake{data: map[string][]Object{}}
	x, y := 640100.0, 460100.0
	ps := []Object{
		parcel(Main, "Testowo", "Łąki", "B,RIVa", Box{x, y, x + 40, y + 100}),
		parcel(East, "Testowo", "Łąki", "RIVa", Box{x + 40, y, x + 80, y + 100}),
		parcel(Corner, "Testowo", "Łąki", "RV", Box{x + 40, y + 100, x + 80, y + 200}),
		parcel(Road, "Testowo", "Łąki", "dr", Box{x, y - 10, x + 80, y}),
		parcel(WithSheet, "Miasto", "Nowe Łąki", "Bp", Box{x + 500, y, x + 520, y + 50}),
		parcel("146501_1.0001.1", "Obca", "Obca", "B", Box{641990, 460500, 642050, 460550}), // another county
	}
	for i := range Dense {
		dx, dy := 641005+float64(i%33)*30, 461005+float64(i/33)*29
		ps = append(ps, parcel(fmt.Sprintf("141804_4.0017.%d", i+1), "Testowo", "Gęste", "RV", Box{dx, dy, dx + 10, dy + 10}))
	}
	f.data["egib/dzialki"] = ps
	f.data["egib/budynki"] = []Object{
		{Box: Box{x + 10, y + 10, x + 20, y + 20}, Props: map[string]string{"ID_BUDYNKU": "141804_4.0016.1_BUD", "RODZAJ": "m", "KONDYGNACJE_NADZIEMNE": "2"}},
		{Box: Box{x + 510, y + 10, x + 515, y + 20}, Props: map[string]string{"ID_BUDYNKU": "141801_1.0001.2_BUD", "RODZAJ": "g"}},
		// Its wall crosses the border of Main by 10 cm: that does not make it a building on Main.
		{Box: Box{x + 39.9, y + 50, x + 50, y + 60}, Props: map[string]string{"ID_BUDYNKU": "141804_4.0016.3_BUD", "RODZAJ": "i"}},
	}
	at := func(dx, dy float64) Box { return Box{x + dx, y + dy, x + dx + 1, y + dy + 1} }
	f.data["rcn/dzialki"] = []Object{
		price(1, at(60, 50), map[string]string{"DZI_ID_DZIALKI": East, "DZI_POW_EWID": "4000", "NIER_POW_GRUNTU": "4000", "TRAN_CENA_BRUTTO": "800000.00", "NIER_CENA_BRUTTO": "800000", "DZI_PRZEZN_WMPZP": "budownictwoMieszkanioweJednorodzinne", "DZI_ADRES": "MSC:Testowo;UL:Leśna;NR_PORZ:3"}),
		price(2, at(60, 150), map[string]string{"DZI_ID_DZIALKI": Corner, "DZI_POW_EWID": "4000", "NIER_POW_GRUNTU": "4000", "TRAN_CENA_BRUTTO": "100000", "NIER_UDZIAL": "1/2",
			"DZI_PRZEZN_WMPZP": "MN, KW WA5M/00012345/6"}),
		price(3, at(510, 20), map[string]string{"DZI_ID_DZIALKI": WithSheet, "DZI_POW_EWID": "1000", "NIER_POW_GRUNTU": "2500", "TRAN_CENA_BRUTTO": "300000"}),
	}
	f.data["rcn/budynki"] = []Object{price(11, at(60, 50), map[string]string{"BUD_ID_BUDYNKU": "b", "BUD_RODZAJ": "m", "BUD_POW_UZYT": "100", "TRAN_CENA_BRUTTO": "1"})}
	hidden := price(22, at(10, 10), nil)
	hidden.Hidden = true
	f.data["rcn/lokale"] = []Object{price(21, at(510, 20), map[string]string{"LOK_ID_LOKALU": "l", "LOK_FUNKCJA": "mieszkalna", "LOK_POW_UZYT": "50", "TRAN_CENA_BRUTTO": "600000", "NIER_RODZAJ": "nieruchomoscLokalowa"}), hidden}

	f.bdot = archive(t, "linia elektroenergetyczna średniego napięcia")
	s := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(s.Close)
	f.URL = s.URL
	return f
}

// NoPowerLines leaves the layer of lines in place, but without any power line.
func (f *Fake) NoPowerLines(t testing.TB) {
	b := archive(t, "linia telekomunikacyjna")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bdot = b
}

// Edit changes the objects of one layer.
func (f *Fake) Edit(layer string, e func([]Object) []Object) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data[layer] = e(append([]Object(nil), f.data[layer]...))
}

// Hook sees every request first; returning true means it has answered.
func (f *Fake) Hook(h func(w http.ResponseWriter, path string, q url.Values) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hook = h
}

var (
	corner = regexp.MustCompile(`Corner>([\d.]+) ([\d.]+)</gml`)
	prefix = regexp.MustCompile(`<fes:ValueReference>(\w+)</fes:ValueReference><fes:Literal>(\w+)\*<`)
)

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := r.URL.Query()
	path := strings.Trim(r.URL.Path, "/")
	if f.hook != nil && f.hook(w, path, q) {
		return
	}
	if strings.HasPrefix(path, "bdot") {
		w.Write(f.bdot)
		return
	}
	all, ok := f.data[path+"/"+strings.TrimPrefix(q.Get("TYPENAMES"), "ms:")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	filter := q.Get("FILTER")
	box := corner.FindAllStringSubmatch(filter, 2)
	like := prefix.FindStringSubmatch(filter)
	var found []Object
	for _, o := range all {
		if len(box) == 2 {
			n := func(i, j int) float64 { v, _ := strconv.ParseFloat(box[i][j], 64); return v }
			// The WFS puts northing first.
			if o.Hidden || o.Box.X1 < n(0, 2) || o.Box.X0 > n(1, 2) || o.Box.Y1 < n(0, 1) || o.Box.Y0 > n(1, 1) {
				continue
			}
		}
		if like != nil && !strings.HasPrefix(o.Props[like[1]], like[2]) {
			continue
		}
		found = append(found, o)
	}
	if q.Get("RESULTTYPE") == "hits" {
		fmt.Fprintf(w, head, strconv.Itoa(len(found)), 0)
		fmt.Fprint(w, tail)
		return
	}
	f.Pages++
	matched := strconv.Itoa(len(found))
	start, _ := strconv.Atoi(q.Get("STARTINDEX"))
	count, _ := strconv.Atoi(q.Get("COUNT"))
	found = found[min(start, len(found)):]
	found = found[:min(count, pageLimit, len(found))]
	if len(found) == 0 || len(found) == pageLimit {
		matched = "unknown"
	}
	fmt.Fprintf(w, head, matched, len(found))
	for i, o := range found { // gml:id depends on the response, so it must not serve as an identity
		b := o.Box
		fmt.Fprintf(w, `<wfs:member><ms:o gml:id="o.%d"><ms:geom><gml:Polygon><gml:exterior><gml:LinearRing><gml:posList>%[2]f %[3]f %[2]f %[5]f %[4]f %[5]f %[4]f %[3]f %[2]f %[3]f</gml:posList></gml:LinearRing></gml:exterior></gml:Polygon></ms:geom>`,
			i, b.Y0, b.X0, b.Y1, b.X1)
		for k, v := range o.Props {
			fmt.Fprintf(w, "<ms:%s>%s</ms:%s>", k, html.EscapeString(v), k)
		}
		fmt.Fprint(w, "</ms:o></wfs:member>")
	}
	fmt.Fprint(w, tail)
}

const (
	head = `<?xml version='1.0' encoding="UTF-8" ?><wfs:FeatureCollection xmlns:ms="m" xmlns:gml="http://www.opengis.net/gml/3.2" xmlns:wfs="http://www.opengis.net/wfs/2.0" numberMatched="%s" numberReturned="%d">`
	tail = `</wfs:FeatureCollection>`
)

// WKB builds a little-endian GeoPackage geometry, easting first.
func WKB(kind uint32, pts ...float64) []byte {
	b := bytes.NewBufferString("GP\x00\x01")
	put := func(v uint32) { binary.Write(b, binary.LittleEndian, v) }
	put(2180)
	b.WriteByte(1)
	put(kind)
	if kind == 3 {
		put(1)
	}
	if kind != 1 {
		put(uint32(len(pts) / 2))
	}
	for _, p := range pts {
		binary.Write(b, binary.LittleEndian, math.Float64bits(p))
	}
	return b.Bytes()
}

func archive(t testing.TB, line string) []byte {
	t.Helper()
	x, y := 640100.0, 460100.0
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	for layer, l := range map[string]struct {
		cols string
		rows [][]any
	}{
		"ADJA_A": {"RODZAJ,NAZWA,IDENTYFIKATORTERYTJEDNOSTKI", [][]any{
			{WKB(3, 640000, 460000, 642000, 460000, 642000, 462000, 640000, 462000, 640000, 460000), "powiat", "testowy", County},
			{WKB(3, 640000, 460000, 641000, 460000, 641000, 461000, 640000, 460000), "gmina", "Testowo", "1418044"}}},
		"SULN_L": {"RODZAJ,KATEGORIAISTNIENIA", [][]any{
			{WKB(2, x-300, y, x-300, y+500), line, "eksploatowany"},
			{WKB(2, x-50, y, x-50, y+500), "linia telekomunikacyjna", nil}}},
		"PTLZ_A": {"RODZAJ,KATEGORIA", [][]any{{WKB(3, x, y+75, x+40, y+75, x+40, y+100, x, y+100, x, y+75), "las", "liściasty"}}},
		"SKJZ_L": {"KLASADROGI,KATEGORIAZARZADZANIA,ULICACECHA,ULICANAZWA1,ULICANAZWA2,NUMERDROGI,MATERIALNAWIERZCHNI,SZEROKOSCNAWIERZCHNI,KATEGORIAISTNIENIA", [][]any{
			{WKB(2, x-100, y-5, x+200, y-5), "droga lokalna", "gminna", "ulica", "Leśna", nil, nil, "masa bitumiczna", 5.5, "eksploatowany"}}},
	} {
		path := filepath.Join(t.TempDir(), "l.gpkg")
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("CREATE TABLE OT_" + layer + "(geometria BLOB," + l.cols + ")"); err != nil {
			t.Fatal(err)
		}
		for _, r := range l.rows {
			if _, err := db.Exec("INSERT INTO OT_"+layer+" VALUES (?"+strings.Repeat(",?", len(r)-1)+")", r...); err != nil {
				t.Fatal(err)
			}
		}
		db.Close()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		e, _ := z.CreateHeader(&zip.FileHeader{Name: "PL.PZGiK.1__OT_" + layer + ".gpkg", Method: zip.Deflate, Modified: time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)})
		e.Write(b)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
