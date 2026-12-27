package mapy

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/mjasion/balena-home/dzialki/internal/geo"
)

// DB is an open, read-only mapy.db.
type DB struct {
	db     *sql.DB
	info   os.FileInfo
	county []geo.Geom
}

var ErrNotFound = errors.New("nie znaleziono")

func Open(path string) (*DB, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	// immutable: the file is only ever replaced as a whole, never modified.
	db, err := open(path, "mode=ro&immutable=1&_pragma=cache_size(-16000)&_pragma=query_only(1)")
	if err != nil {
		return nil, err
	}
	d := &DB{db: db, info: info}
	var v int
	if err = pin(db, 3); err != nil {
		db.Close()
		return nil, err
	}
	if err = db.QueryRow("PRAGMA user_version").Scan(&v); err == nil && v != SchemaVersion {
		err = fmt.Errorf("mapy.db ma wersję %d, program wymaga %d: uruchom import", v, SchemaVersion)
	}
	if err == nil {
		err = d.near(context.Background(), "obiekty", "o.geom", "AND o.warstwa='powiat'", geo.Box{MaxX: 1e6, MaxY: 1e6}, func(r *sql.Rows) error {
			var b []byte
			if err := r.Scan(&b); err != nil {
				return err
			}
			g, err := geo.Decode(b)
			d.county = append(d.county, g)
			return err
		})
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return d, nil
}

// pin opens all n connections now and keeps them. One opened later would read
// whatever file has the same name by then, so an import could mix two databases.
func pin(db *sql.DB, n int) error {
	db.SetMaxOpenConns(n)
	db.SetMaxIdleConns(n)
	for range n {
		c, err := db.Conn(context.Background())
		if err != nil {
			return err
		}
		defer c.Close() // back to the pool, once all of them are open
		if err := c.PingContext(context.Background()); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) Close() error { return d.db.Close() }

// Current reports whether path still names the file this DB was opened from.
func (d *DB) Current(path string) bool {
	i, err := os.Stat(path)
	return err == nil && os.SameFile(i, d.info)
}

type Source struct {
	Source  string `json:"zrodlo"`
	County  string `json:"powiat"`
	Total   int    `json:"w_usludze"`
	Avail   int    `json:"dostepne"`
	Stored  int    `json:"zapisane"`
	Date    string `json:"dane_do"`
	Fetched string `json:"pobrano"`
}

func (d *DB) Sources(ctx context.Context) (out []Source, err error) {
	err = d.each(ctx, "SELECT zrodlo,powiat,w_usludze,dostepne,zapisane,data_danych,pobrano FROM zrodla ORDER BY 1,2", nil, func(r *sql.Rows) error {
		var s Source
		err := r.Scan(&s.Source, &s.County, &s.Total, &s.Avail, &s.Stored, &s.Date, &s.Fetched)
		out = append(out, s)
		return err
	})
	return out, err
}

func (d *DB) each(ctx context.Context, q string, args []any, f func(*sql.Rows) error) error {
	rows, err := d.db.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := f(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// near visits rows of an indexed table (alias o) whose box intersects b.
func (d *DB) near(ctx context.Context, table, cols, where string, b geo.Box, f func(*sql.Rows) error, args ...any) error {
	return d.each(ctx, "SELECT "+cols+" FROM "+table+"_r r JOIN "+table+" o ON o.nr=r.nr WHERE r.x0<=? AND r.x1>=? AND r.y0<=? AND r.y1>=? "+where,
		append([]any{b.MaxX, b.MinX, b.MaxY, b.MinY}, args...), f)
}

// covered reports whether the circle around p lies inside the imported counties.
func (d *DB) covered(p geo.Point, r float64) bool {
	for i := range 36 {
		s, c := math.Sincos(float64(i) * math.Pi / 18)
		q := geo.Point{X: p.X + r*c, Y: p.Y + r*s}
		if !slices.ContainsFunc(d.county, func(g geo.Geom) bool { return g.Contains(q) }) {
			return false
		}
	}
	return true
}

type Parcel struct {
	ID       string  `json:"id"`
	Number   string  `json:"numer"`
	Commune  string  `json:"gmina"`
	Precinct string  `json:"obreb"`
	Area     float64 `json:"powierzchnia_ewidencyjna_m2,omitempty"`
	GeomArea float64 `json:"powierzchnia_z_geometrii_m2"`
	Width    float64 `json:"szerokosc_m"`
	Length   float64 `json:"dlugosc_m"`
	Classes  string  `json:"klasouzytki"`
	Lat      float64 `json:"lat"`
	Lon      float64 `json:"lon"`
	Map      string  `json:"geoportal"`
	geom     geo.Geom
	nr       int64
}

// Subqueries, so the columns also work in near, which joins only the index.
const parcelCols = "o.nr,o.id,o.numer,(SELECT gmina FROM obreby WHERE nr=o.obreb),(SELECT nazwa FROM obreby WHERE nr=o.obreb),COALESCE(o.pow_ewid,0),o.pow_geom,o.szer,o.dl,o.klasy,o.geom"

func scanParcel(r *sql.Rows, extra ...any) (p Parcel, err error) {
	var b []byte
	if err = r.Scan(append([]any{&p.nr, &p.ID, &p.Number, &p.Commune, &p.Precinct, &p.Area, &p.GeomArea, &p.Width, &p.Length, &p.Classes, &b}, extra...)...); err != nil {
		return p, err
	}
	if p.geom, err = geo.Decode(b); err != nil {
		return p, err
	}
	p.Lat, p.Lon = geo.ToWGS84(p.geom.Centroid())
	p.Lat, p.Lon = math.Round(p.Lat*1e6)/1e6, math.Round(p.Lon*1e6)/1e6
	p.Map = "https://mapy.geoportal.gov.pl/imap/Imgp_2.html?identifyParcel=" + url.QueryEscape(p.ID)
	return p, nil
}

func (d *DB) parcels(ctx context.Context, id string) (out []Parcel, err error) {
	err = d.each(ctx, "SELECT "+parcelCols+" FROM dzialki o WHERE o.id=?", []any{strings.TrimSpace(id)}, func(r *sql.Rows) error {
		p, err := scanParcel(r)
		out = append(out, p)
		return err
	})
	if err == nil && len(out) == 0 {
		err = fmt.Errorf("działka %q: %w w bazie", id, ErrNotFound)
	}
	return out, err
}

func (d *DB) HasParcel(ctx context.Context, id string) (bool, error) {
	_, err := d.parcels(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// ---- search

const maxUnbuilt = 5000

type Search struct {
	ID, Number, Commune, Precinct string
	Area, Tolerance               float64 // m², percent
	MinWidth                      float64
	NearID                        string
	Lat, Lon, Radius              float64
	Unbuilt                       bool
	Limit                         int
}

type Hit struct {
	Parcel
	Diff     *float64 `json:"roznica_powierzchni_proc,omitempty"`
	Distance *float64 `json:"odleglosc_m,omitempty"`
	Built    bool     `json:"zabudowana"`
}

type SearchResult struct {
	Found int   `json:"znaleziono"`
	Hits  []Hit `json:"dzialki"`
	Edge  bool  `json:"-"` // part of the circle lies outside the imported counties
}

// precincts resolves place names. An unknown name is an error listing valid ones,
// because an empty result would look like "no such parcel".
func (d *DB) precincts(ctx context.Context, commune, precinct string) (ids []int64, err error) {
	c, p := normalize(commune), normalize(precinct)
	var communes, names []string
	exact := false
	type row struct {
		nr  int64
		hit bool // the name or the number is exactly the one asked for
	}
	var rows []row
	err = d.each(ctx, "SELECT nr,id,gmina,nazwa,gmina_norm,nazwa_norm FROM obreby ORDER BY gmina,nazwa", nil, func(r *sql.Rows) error {
		var nr int64
		var id, g, n, gn, nn string
		if err := r.Scan(&nr, &id, &g, &n, &gn, &nn); err != nil {
			return err
		}
		if !slices.Contains(communes, g) {
			communes = append(communes, g)
		}
		if c != "" && !strings.Contains(gn, c) && !strings.HasPrefix(id, strings.TrimSpace(commune)) {
			return nil
		}
		names = append(names, n)
		number := id[strings.LastIndex(id, ".")+1:]
		hit := p != "" && (nn == p || id == strings.TrimSpace(precinct) || strings.TrimLeft(number, "0") == strings.TrimLeft(p, "0"))
		if hit || strings.Contains(nn, p) {
			exact = exact || hit
			rows = append(rows, row{nr, hit})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("nie znam gminy %q; w bazie są: %s", commune, strings.Join(communes, ", "))
	}
	if len(rows) == 0 {
		slices.Sort(names)
		return nil, fmt.Errorf("nie znam obrębu %q; dostępne: %s", precinct, strings.Join(slices.Compact(names), ", "))
	}
	for _, r := range rows {
		if !exact || r.hit { // "Piaseczno" should not also return "Nowe Piaseczno", nor "2" also "12"
			ids = append(ids, r.nr)
		}
	}
	return ids, nil
}

func (d *DB) Find(ctx context.Context, s Search) (*SearchResult, error) {
	from, where := "dzialki o", "1=1"
	var args []any
	cond := func(q string, a ...any) { where += " AND " + q; args = append(args, a...) }
	var center *geo.Geom
	if s.NearID != "" {
		p, err := d.parcels(ctx, s.NearID)
		if err != nil {
			return nil, err
		}
		center = &p[0].geom
	} else if s.Lat != 0 || s.Lon != 0 {
		g := geo.PointGeom(geo.FromWGS84(s.Lat, s.Lon))
		if !slices.ContainsFunc(d.county, func(c geo.Geom) bool { return c.Contains(g.Centroid()) }) {
			return nil, errors.New("punkt leży poza powiatami z bazy (piaseczyński, pruszkowski, grodziski)")
		}
		center = &g
	}
	if center != nil {
		b := center.Box().Expand(s.Radius)
		from = "dzialki_r r JOIN dzialki o ON o.nr=r.nr"
		cond("r.x0<=? AND r.x1>=? AND r.y0<=? AND r.y1>=?", b.MaxX, b.MinX, b.MaxY, b.MinY)
	}
	if s.Commune != "" || s.Precinct != "" {
		ids, err := d.precincts(ctx, s.Commune, s.Precinct)
		if err != nil {
			return nil, err
		}
		cond("o.obreb IN (" + strings.Trim(strings.Repeat("?,", len(ids)), ",") + ")")
		for _, i := range ids {
			args = append(args, i)
		}
	}
	if s.ID != "" {
		cond("o.id=?", strings.TrimSpace(s.ID))
	}
	if s.Number != "" {
		cond("o.numer=?", strings.TrimSpace(s.Number))
	}
	if s.Area > 0 {
		t := s.Area * s.Tolerance / 100
		cond("COALESCE(o.pow_ewid,o.pow_geom) BETWEEN ? AND ?", s.Area-t, s.Area+t)
	}
	if s.MinWidth > 0 {
		cond("o.szer>=?", s.MinWidth)
	}
	type cand struct {
		nr         int64
		diff, dist float64
	}
	var cands []cand
	err := d.each(ctx, "SELECT o.nr,COALESCE(o.pow_ewid,o.pow_geom),CASE WHEN ? THEN o.geom END FROM "+from+" WHERE "+where, append([]any{center != nil}, args...), func(r *sql.Rows) error {
		var c cand
		var b []byte
		if err := r.Scan(&c.nr, &c.diff, &b); err != nil {
			return err
		}
		if s.Area > 0 {
			c.diff = (c.diff/s.Area - 1) * 100
		}
		if center != nil {
			g, err := geo.Decode(b)
			if err != nil {
				return err
			}
			if c.dist = geo.Distance(g, *center); c.dist > s.Radius {
				return nil
			}
		}
		cands = append(cands, c)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if s.Unbuilt && len(cands) > maxUnbuilt { // every candidate needs its buildings checked
		return nil, fmt.Errorf("warunkom odpowiada %d działek, za dużo, by sprawdzić zabudowę każdej (limit %d): zawęź obręb, powierzchnię albo promień", len(cands), maxUnbuilt)
	}
	slices.SortFunc(cands, func(a, b cand) int {
		if s.Area > 0 {
			if c := cmp.Compare(math.Abs(a.diff), math.Abs(b.diff)); c != 0 {
				return c
			}
		}
		return cmp.Or(cmp.Compare(a.dist, b.dist), cmp.Compare(a.nr, b.nr))
	})
	res := &SearchResult{Hits: []Hit{}, Edge: center != nil && !d.covered(center.Centroid(), s.Radius)}
	for _, c := range cands {
		if len(res.Hits) >= s.Limit && !s.Unbuilt {
			res.Found = len(cands)
			break
		}
		var h Hit
		err := d.each(ctx, "SELECT "+parcelCols+" FROM dzialki o WHERE o.nr=?", []any{c.nr}, func(r *sql.Rows) (err error) {
			h.Parcel, err = scanParcel(r)
			return err
		})
		if err != nil {
			return nil, err
		}
		on, _, err := d.buildings(ctx, h.geom, 0)
		if err != nil {
			return nil, err
		}
		if h.Built = len(on) > 0; h.Built && s.Unbuilt {
			continue
		}
		res.Found++
		if len(res.Hits) >= s.Limit {
			continue
		}
		if s.Area > 0 {
			v := round1(c.diff)
			h.Diff = &v
		}
		if center != nil {
			v := round1(c.dist)
			h.Distance = &v
		}
		res.Hits = append(res.Hits, h)
	}
	return res, nil
}

// ---- report

type Neighbour struct {
	ID      string  `json:"id"`
	Area    float64 `json:"powierzchnia_m2"`
	Classes string  `json:"klasouzytki"`
	Border  float64 `json:"wspolna_granica_m"`
	Corner  bool    `json:"tylko_naroznik,omitempty"`
	Road    bool    `json:"droga_w_ewidencji,omitempty"`
	Built   bool    `json:"zabudowana"`
}

type Building struct {
	ID       string  `json:"id"`
	Kind     string  `json:"rodzaj"`
	Floors   *int    `json:"kondygnacje_nadziemne,omitempty"`
	Area     float64 `json:"powierzchnia_zabudowy_m2"`
	Distance float64 `json:"odleglosc_m"`
	Share    float64 `json:"czesc_na_dzialce_proc,omitempty"`
}

type Object struct {
	Kind     string  `json:"rodzaj"`
	Name     string  `json:"nazwa,omitempty"`
	Surface  string  `json:"nawierzchnia,omitempty"`
	Width    float64 `json:"szerokosc_nawierzchni_m,omitempty"`
	State    string  `json:"stan,omitempty"`
	Distance float64 `json:"odleglosc_m"`
}

type Price struct {
	Date     string  `json:"data"`
	Parcel   string  `json:"dzialka,omitempty"`
	Address  string  `json:"adres,omitempty"`
	Kind     string  `json:"rodzaj_nieruchomosci"`
	Deal     string  `json:"rodzaj_transakcji"`
	Zoning   string  `json:"przeznaczenie,omitempty"`
	Use      string  `json:"rodzaj,omitempty"`
	Total    float64 `json:"cena_calej_transakcji_zl,omitempty"`
	Area     float64 `json:"powierzchnia_m2,omitempty"`
	PerM2    float64 `json:"cena_za_m2_zl,omitempty"`
	Note     string  `json:"uwaga_do_ceny_za_m2,omitempty"`
	Distance float64 `json:"odleglosc_m"`
	tran     string
}

type PriceGroup struct {
	Label   string  `json:"grupa"`
	Count   int     `json:"transakcji_w_promieniu"`
	Priced  int     `json:"z_cena_za_m2"`
	Median  float64 `json:"mediana_zl_m2,omitempty"`
	Low     float64 `json:"kwartyl_dolny_zl_m2,omitempty"`
	High    float64 `json:"kwartyl_gorny_zl_m2,omitempty"`
	Unsure  int     `json:"z_cena_niepewna_poza_mediana,omitempty"`
	UnsureM float64 `json:"mediana_cen_niepewnych_zl_m2,omitempty"`
	Nearest []Price `json:"najblizsze"`
}

type Report struct {
	Parcel       Parcel       `json:"dzialka"`
	Group        string       `json:"grupa_rejestrowa,omitempty"`
	Perimeter    float64      `json:"obwod_m"`
	Neighbours   []Neighbour  `json:"sasiedzi"`
	OnParcel     []Building   `json:"budynki_na_dzialce"`
	NearCount    int          `json:"budynki_w_promieniu_50_m"`
	Near         []Building   `json:"najblizsze_budynki"`
	Roads        []Object     `json:"drogi"`
	Lines        []Object     `json:"linie_energetyczne"`
	Forest       []Object     `json:"las_i_zadrzewienia"`
	ForestShare  float64      `json:"zadrzewienie_na_dzialce_proc"`
	Prices       []PriceGroup `json:"ceny"`
	Restrictions []string     `json:"zastrzezenia"`
}

const (
	lineRadius, forestRadius, roadRadius, nearRadius = 1000.0, 500.0, 200.0, 50.0
	// Parcels this close are neighbours; along the border itself the vertices of the
	// two may differ more, so its length is measured with a wider tolerance.
	borderTol, borderLengthTol = 0.05, 0.2
)

var buildingKinds = map[string]string{"m": "mieszkalny", "g": "gospodarczy (produkcyjny, usługowy lub rolniczy)", "t": "transportu i łączności", "k": "oświaty, nauki, kultury lub sportu",
	"z": "szpitala lub opieki zdrowotnej", "b": "biurowy", "h": "handlowo-usługowy", "p": "przemysłowy", "s": "zbiornik, silos lub magazyn", "i": "niemieszkalny inny",
	"produkcyjnyUslugowyIGospodarczy": "gospodarczy (produkcyjny, usługowy lub rolniczy)", "transportuILacznosci": "transportu i łączności",
	"oswiatyNaukiIKulturyOrazSportu": "oświaty, nauki, kultury lub sportu", "szpitalaIInneBudynkiOpiekiZdrowotnej": "szpitala lub opieki zdrowotnej",
	"handlowoUslugowy": "handlowo-usługowy", "przemyslowy": "przemysłowy", "zbiornikSilosIBudynekMagazynowy": "zbiornik, silos lub magazyn",
	"budynekNiemieszkalny": "niemieszkalny inny"}

// buildings returns those standing on g and those within r metres of it.
func (d *DB) buildings(ctx context.Context, g geo.Geom, r float64) (on, near []Building, err error) {
	err = d.near(ctx, "budynki", "o.id,o.rodzaj,o.kond_nad,o.pow,o.geom", "", g.Box().Expand(r), func(rows *sql.Rows) error {
		var b Building
		var fl sql.NullInt64
		var blob []byte
		if err := rows.Scan(&b.ID, &b.Kind, &fl, &b.Area, &blob); err != nil {
			return err
		}
		h, err := geo.Decode(blob)
		if err != nil {
			return err
		}
		if fl.Valid {
			v := int(fl.Int64)
			b.Floors = &v
		}
		if k := buildingKinds[b.Kind]; k != "" {
			b.Kind = k
		}
		b.Distance = round1(geo.Distance(g, h))
		if b.Distance == 0 {
			// A wall drawn a few centimetres over the border is not a building here,
			// but a small part of a large one may still cover the parcel. An overlap
			// that cannot be measured (negative) counts as a building.
			if s := geo.ShareInside(h, g); s < 0 || s > 0.02 || s*b.Area >= 5 || geo.ShareInside(g, h) > 0.02 {
				b.Share = math.Round(max(0, s) * 100)
				on = append(on, b)
				return nil
			}
		}
		if b.Distance <= r && r > 0 {
			near = append(near, b)
		}
		return nil
	})
	slices.SortFunc(near, func(a, b Building) int { return cmp.Compare(a.Distance, b.Distance) })
	return on, near, err
}

func (d *DB) objects(ctx context.Context, g geo.Geom, layer string, r float64, f func(Object, geo.Geom)) error {
	box := g.Box()
	return d.near(ctx, "obiekty", "o.rodzaj,o.nazwa,o.nawierzchnia,COALESCE(o.szerokosc,0),o.stan,o.geom", "AND o.warstwa=?", box.Expand(r), func(rows *sql.Rows) error {
		var o Object
		var blob []byte
		if err := rows.Scan(&o.Kind, &o.Name, &o.Surface, &o.Width, &o.State, &blob); err != nil {
			return err
		}
		h, err := geo.Decode(blob)
		if err != nil {
			return err
		}
		if o.Distance = round1(geo.Distance(g, h)); o.Distance <= r {
			f(o, h)
		}
		return nil
	}, layer)
}

// nearestByKind keeps the closest object for every key, closest first.
func nearestByKind(in []Object, key func(Object) string, limit int) []Object {
	slices.SortStableFunc(in, func(a, b Object) int { return cmp.Compare(a.Distance, b.Distance) })
	seen, out := map[string]bool{}, []Object{}
	for _, o := range in {
		if k := key(o); !seen[k] && len(out) < limit {
			seen[k] = true
			out = append(out, o)
		}
	}
	return out
}

// nearest returns the n closest objects and, so that a close minor line does not
// hide a distant major one, the closest of every kind missing among them.
func nearest(in []Object, n int) []Object {
	slices.SortStableFunc(in, func(a, b Object) int { return cmp.Compare(a.Distance, b.Distance) })
	seen, out := map[string]bool{}, []Object{}
	for _, o := range in {
		if len(out) < n || !seen[o.Kind] {
			seen[o.Kind] = true
			out = append(out, o)
		}
	}
	return out
}

func isRoad(classes string) bool {
	return slices.ContainsFunc(strings.Split(classes, ","), func(c string) bool { return strings.TrimSpace(c) == "dr" })
}

func (d *DB) Report(ctx context.Context, id string, priceRadius float64, priceYears int) (*Report, error) {
	ps, err := d.parcels(ctx, id)
	if err != nil {
		return nil, err
	}
	p := ps[0]
	r := &Report{Parcel: p, Perimeter: round1(p.geom.Perimeter()), Neighbours: []Neighbour{}, OnParcel: []Building{}, Near: []Building{}, Restrictions: []string{}}
	warn := func(f string, a ...any) { r.Restrictions = append(r.Restrictions, fmt.Sprintf(f, a...)) }
	if len(ps) > 1 {
		warn("W ewidencji jest %d obiektów o tym identyfikatorze; raport opisuje pierwszy.", len(ps))
	}
	if p.Area > 0 && math.Abs(p.GeomArea/p.Area-1) > 0.05 {
		warn("Powierzchnia z geometrii różni się od ewidencyjnej o %.0f%%: sprawdź granice.", (p.GeomArea/p.Area-1)*100)
	}
	if err := d.db.QueryRowContext(ctx, "SELECT grupa FROM dzialki WHERE nr=?", p.nr).Scan(&r.Group); err != nil {
		return nil, err
	}

	var next []Parcel
	if err := d.near(ctx, "dzialki", parcelCols, "", p.geom.Box().Expand(borderTol), func(rows *sql.Rows) error {
		q, err := scanParcel(rows)
		if err == nil && q.nr != p.nr && geo.Distance(p.geom, q.geom) <= borderTol {
			next = append(next, q)
		}
		return err
	}); err != nil {
		return nil, err
	}
	road, roadCorner := 0.0, false
	for _, q := range next {
		on, _, err := d.buildings(ctx, q.geom, 0)
		if err != nil {
			return nil, err
		}
		n := Neighbour{ID: q.ID, Area: cmp.Or(q.Area, q.GeomArea), Classes: q.Classes, Border: round1(geo.SharedBorder(p.geom, q.geom, borderLengthTol)), Road: isRoad(q.Classes), Built: len(on) > 0}
		n.Corner = n.Border < 0.5
		if n.Road && !n.Corner {
			road += n.Border
		}
		roadCorner = roadCorner || n.Road && n.Corner
		r.Neighbours = append(r.Neighbours, n)
	}
	slices.SortFunc(r.Neighbours, func(a, b Neighbour) int { return cmp.Or(cmp.Compare(b.Border, a.Border), cmp.Compare(a.ID, b.ID)) })
	switch {
	case road == 0 && roadCorner:
		warn("Działka styka się z działką o użytku „dr” tylko narożnikiem: dostęp do drogi publicznej trzeba sprawdzić osobno.")
	case road == 0:
		warn("Żadna sąsiednia działka z bazy nie ma użytku „dr”: dostęp do drogi publicznej trzeba sprawdzić osobno (służebność, droga wewnętrzna). To nie dowodzi braku dostępu.")
	default:
		warn("Sąsiedztwo działki drogowej nie potwierdza, że droga jest publiczna i urządzona.")
	}

	on, near, err := d.buildings(ctx, p.geom, nearRadius)
	if err != nil {
		return nil, err
	}
	r.OnParcel, r.NearCount = append(r.OnParcel, on...), len(near)
	r.Near = append(r.Near, near[:min(5, len(near))]...)

	var roads, lines, forest []Object
	unknown := false
	if err := d.objects(ctx, p.geom, "droga", roadRadius, func(o Object, _ geo.Geom) { roads = append(roads, o) }); err != nil {
		return nil, err
	}
	if err := d.objects(ctx, p.geom, "linia", lineRadius, func(o Object, _ geo.Geom) { lines = append(lines, o) }); err != nil {
		return nil, err
	}
	if err := d.objects(ctx, p.geom, "las", forestRadius, func(o Object, g geo.Geom) {
		forest = append(forest, o)
		if o.Distance == 0 {
			s := geo.ShareInside(p.geom, g)
			unknown = unknown || s < 0
			r.ForestShare += 100 * max(0, s)
		}
	}); err != nil {
		return nil, err
	}
	r.ForestShare = min(100, math.Round(r.ForestShare))
	if unknown {
		warn("Działka jest zbyt wąska, by policzyć udział zadrzewienia: podana wartość może być zaniżona.")
	}
	r.Roads = nearestByKind(roads, func(o Object) string { return o.Kind + o.Name + o.Surface }, 6)
	r.Lines, r.Forest = nearest(lines, 6), nearest(forest, 4)
	warn("Brak w bazie nie znaczy, że obiekt nie istnieje. Sprawdzono: budynki w promieniu %.0f m, drogi %.0f m, linie %.0f m, las %.0f m od granicy działki. Listy pokazują najbliższe obiekty, nie wszystkie.", nearRadius, roadRadius, lineRadius, forestRadius)
	warn("Linie: BDOT10k zawiera tylko napowietrzne linie średniego, wysokiego i najwyższego napięcia. Nie ma w nim linii niskiego napięcia ani kabli w ziemi, a dane bywają nieaktualne. Pusta lista znaczy „brak w bazie w promieniu %.0f m”, nie „linii nie ma”.", lineRadius)
	warn("Odległości od dróg liczone są do osi jezdni (BDOT10k), od linii do osi linii, w metrach od granicy działki.")

	if r.Prices, err = d.prices(ctx, p, priceRadius, priceYears); err != nil {
		return nil, err
	}
	reach := max(lineRadius, priceRadius) + math.Hypot(p.Width, p.Length)/2
	if !d.covered(p.geom.Centroid(), reach) {
		warn("Część sprawdzanego obszaru leży poza powiatami piaseczyńskim, pruszkowskim i grodziskim, gdzie baza nie ma danych: sąsiedzi, linie, lasy i ceny mogą być niepełne.")
	}
	return r, nil
}

func (d *DB) prices(ctx context.Context, p Parcel, radius float64, years int) ([]PriceGroup, error) {
	type group struct {
		label, layer string
		match        func(Price) bool
	}
	unbuilt := func(x Price) bool { return x.Kind == "nieruchomoscGruntowaNiezabudowana" }
	groups := []group{
		{"grunty niezabudowane pod zabudowę (według planu, a bez planu według użytku)", "dzialki", func(x Price) bool { return unbuilt(x) && buildable(x) }},
		{"grunty niezabudowane rolne, leśne, drogi i inne", "dzialki", func(x Price) bool { return unbuilt(x) && !buildable(x) }},
		{"grunty zabudowane (cena obejmuje budynki)", "dzialki", func(x Price) bool { return !unbuilt(x) }},
		{"lokale mieszkalne", "lokale", func(x Price) bool { return x.Use == "mieszkalna" }},
		{"lokale inne (garaże, usługowe, biurowe)", "lokale", func(x Price) bool { return x.Use != "mieszkalna" }},
	}
	all := make([][]Price, len(groups))
	since := time.Now().AddDate(-years, 0, 0).Format(time.DateOnly)
	center := p.geom.Box()
	err := d.near(ctx, "ceny", "o.warstwa,o.transakcja,o.data,o.obiekt,o.adres,o.nier_rodzaj,o.rodzaj_trans,o.przeznaczenie,o.rodzaj,COALESCE(o.cena_trans,0),COALESCE(o.pow_m2,0),COALESCE(o.cena_m2,0),o.uwaga,r.x0,r.y0",
		"AND o.data>=?", center.Expand(radius), func(rows *sql.Rows) error {
			var x Price
			var layer string
			var q geo.Point
			if err := rows.Scan(&layer, &x.tran, &x.Date, &x.Parcel, &x.Address, &x.Kind, &x.Deal, &x.Zoning, &x.Use, &x.Total, &x.Area, &x.PerM2, &x.Note, &q.X, &q.Y); err != nil {
				return err
			}
			if x.Distance = math.Round(geo.Distance(p.geom, geo.PointGeom(q))); x.Distance > radius {
				return nil
			}
			for i, g := range groups {
				if g.layer == layer && g.match(x) {
					all[i] = append(all[i], x)
				}
			}
			return nil
		}, since)
	if err != nil {
		return nil, err
	}
	out := []PriceGroup{}
	for i, g := range groups {
		slices.SortStableFunc(all[i], func(a, b Price) int { return cmp.Or(cmp.Compare(a.Distance, b.Distance), cmp.Compare(b.Date, a.Date)) })
		pg := PriceGroup{Label: g.label, Nearest: []Price{}}
		var per, unsure []float64
		for _, x := range onePerDeal(all[i]) {
			pg.Count++
			// Tenders and enforcement sales are listed, but only free-market prices make the median.
			// A price with a caution (unknown share, incomplete transaction) is counted apart.
			switch {
			case x.PerM2 <= 0 || x.Deal != "wolnyRynek":
			case x.Note == "":
				per = append(per, x.PerM2)
			default:
				unsure = append(unsure, x.PerM2)
			}
			if len(pg.Nearest) < 6 && (x.PerM2 > 0 || len(pg.Nearest) < 3) {
				pg.Nearest = append(pg.Nearest, x)
			}
		}
		slices.Sort(per)
		if pg.Priced = len(per); pg.Priced > 0 {
			pg.Median = math.Round(quantile(per, 0.5))
			if pg.Priced >= 4 {
				pg.Low, pg.High = math.Round(quantile(per, 0.25)), math.Round(quantile(per, 0.75))
			}
		}
		slices.Sort(unsure)
		if pg.Unsure = len(unsure); pg.Unsure > 0 {
			pg.UnsureM = math.Round(quantile(unsure, 0.5))
		}
		out = append(out, pg)
	}
	return out, nil
}

// onePerDeal keeps one record of each transaction, which may list many parcels: the
// first one among those with the most certain price. The order is kept.
func onePerDeal(all []Price) []Price {
	rank := func(x Price) int {
		switch {
		case x.PerM2 <= 0:
			return 2
		case x.Note != "":
			return 1
		}
		return 0
	}
	best := map[string]int{} // transaction -> index
	for i, x := range all {
		if b, ok := best[x.tran]; !ok || rank(x) < rank(all[b]) {
			best[x.tran] = i
		}
	}
	var out []Price
	for i, x := range all {
		if best[x.tran] == i {
			out = append(out, x)
		}
	}
	return out
}

// buildable tells building land from fields, forests and roads, whose prices differ
// several times. The zoning in the register decides; without it, the use does.
func buildable(x Price) bool {
	z := strings.ToLower(x.Zoning)
	if z == "" || z == "brakmpzplubwz" {
		return x.Use == "gruntyZabudowaneIZurbanizowane" || x.Use == "inne"
	}
	return strings.Contains(z, "budownictwo") || strings.Contains(z, "zabudowy") || strings.Contains(z, "produkcyjn")
}

func quantile(sorted []float64, q float64) float64 {
	p := q * float64(len(sorted)-1)
	i := int(p)
	if i+1 >= len(sorted) {
		return sorted[len(sorted)-1]
	}
	return sorted[i] + (p-float64(i))*(sorted[i+1]-sorted[i])
}
