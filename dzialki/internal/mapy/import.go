package mapy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mjasion/balena-home/dzialki/internal/bdot"
	"github.com/mjasion/balena-home/dzialki/internal/geo"
	"github.com/mjasion/balena-home/dzialki/internal/kw"
	"github.com/mjasion/balena-home/dzialki/internal/wfs"
	"golang.org/x/sync/errgroup"
)

// Source and layer names, also used as keys in the zrodla table.
const (
	SrcParcels   = "egib_dzialki"
	SrcBuildings = "egib_budynki"
	SrcBDOT      = "bdot10k_" // + linia, las, droga
	SrcPrices    = "rcn_"     // + dzialki, budynki, lokale
)

var Counties = []string{"1418", "1421", "1405"}

type Config struct {
	Dir      string // where mapy.db lives; temporary files go there too
	EGIB     string
	RCN      string
	BDOT     string // URL with %s for the county code
	Counties []string
	Tile     float64 // metres
	Workers  int
	Force    bool // accept a data set much smaller than the current one
	Client   *wfs.Client
	Log      func(format string, args ...any)
}

func DefaultConfig() Config {
	return Config{
		EGIB:     "https://mapy.geoportal.gov.pl/wss/service/PZGIK/EGIB/WFS/UslugaZbiorcza",
		RCN:      "https://mapy.geoportal.gov.pl/wss/service/rcn",
		BDOT:     "https://opendata.geoportal.gov.pl/bdot10k/schemat2021/GPKG/14/%s_GPKG.zip",
		Counties: Counties, Tile: 1000, Workers: 4,
	}
}

const FileName = "mapy.db"

type importer struct {
	Config
	db    *sql.DB
	tx    *sql.Tx
	mu    sync.Mutex // guards everything below and the transaction
	seen  map[uint64]struct{}
	obr   map[string]int64
	cnt   map[[2]string]int
	last  map[[2]string]string // newest data date
	area  []geo.Geom           // county polygons
	stmt  map[string]*sql.Stmt
	from  map[[2]string][2]int // source -> total, deliverable
	share map[[2]string]bool   // price sources that state the share sold
}

// Import downloads everything into a new file and replaces mapy.db only when the
// result is complete. On any error the current file stays untouched.
func Import(ctx context.Context, c Config) (err error) {
	if err := os.MkdirAll(c.Dir, 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(c.Dir, "import.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("inny import już trwa")
	}
	// Holding the lock, any leftover directory belongs to an interrupted import.
	old, _ := filepath.Glob(filepath.Join(c.Dir, "import-*"))
	for _, d := range old {
		if err := os.RemoveAll(d); err != nil {
			return err
		}
	}
	tmp, err := os.MkdirTemp(c.Dir, "import-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	path := filepath.Join(tmp, FileName)
	db, err := open(path, "_pragma=journal_mode(off)&_pragma=synchronous(off)&_pragma=cache_size(-32000)&_pragma=temp_store(file)")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return err
	}
	m := &importer{Config: c, db: db, seen: map[uint64]struct{}{}, obr: map[string]int64{}, cnt: map[[2]string]int{},
		last: map[[2]string]string{}, stmt: map[string]*sql.Stmt{}, from: map[[2]string][2]int{}, share: map[[2]string]bool{}}
	if m.tx, err = db.BeginTx(ctx, nil); err != nil {
		return err
	}
	defer m.tx.Rollback()
	for _, step := range []struct {
		name string
		f    func(context.Context) error
	}{
		{"BDOT10k", func(ctx context.Context) error { return m.bdot(ctx, tmp) }},
		{"działki", func(ctx context.Context) error {
			return m.egib(ctx, SrcParcels, "ms:dzialki", "ID_DZIALKI", m.parcel)
		}},
		{"budynki", func(ctx context.Context) error {
			return m.egib(ctx, SrcBuildings, "ms:budynki", "ID_BUDYNKU", m.building)
		}},
		{"ceny", m.prices},
		{"ceny za m²", func(ctx context.Context) error { return derivePrices(ctx, m.tx, m.partial()) }},
		{"kontrola", m.check},
	} {
		start := time.Now()
		if err := step.f(ctx); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
		clear(m.seen)
		c.Log("%s: gotowe w %s", step.name, time.Since(start).Round(time.Second))
	}
	if err := m.tx.Commit(); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, indexes+fmt.Sprintf("PRAGMA user_version=%d;", SchemaVersion)); err != nil {
		return err
	}
	var ok string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&ok); err != nil {
		return err
	}
	if ok != "ok" {
		return errors.New("uszkodzony plik wynikowy: " + ok)
	}
	if err := db.Close(); err != nil {
		return err
	}
	if err := fsync(path); err != nil {
		return err
	}
	if err := os.Rename(path, filepath.Join(c.Dir, FileName)); err != nil {
		return err
	}
	return fsync(c.Dir)
}

func fsync(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// fresh reports whether this content was not stored yet. Neighbouring tiles
// return the same objects; copy tells apart identical objects of one response.
func (m *importer) fresh(copy int, parts ...string) bool {
	h := sha256.New()
	fmt.Fprintf(h, "%d", copy)
	for _, p := range parts {
		fmt.Fprintf(h, "|%d|%s", len(p), p)
	}
	k := binary.LittleEndian.Uint64(h.Sum(nil))
	if _, dup := m.seen[k]; dup {
		return false
	}
	m.seen[k] = struct{}{}
	return true
}

func (m *importer) exec(q string, args ...any) (int64, error) {
	s := m.stmt[q]
	if s == nil {
		var err error
		if s, err = m.tx.Prepare(q); err != nil {
			return 0, err
		}
		m.stmt[q] = s
	}
	r, err := s.Exec(args...)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

func (m *importer) index(table string, nr int64, b geo.Box) error {
	_, err := m.exec("INSERT INTO "+table+"_r VALUES (?,?,?,?,?)", nr, b.MinX, b.MaxX, b.MinY, b.MaxY)
	return err
}

func (m *importer) county(id string) string {
	for _, c := range m.Counties {
		if strings.HasPrefix(id, c) {
			return c
		}
	}
	return ""
}

// ---- BDOT10k

func (m *importer) bdot(ctx context.Context, tmp string) error {
	files := make([]string, len(m.Counties))
	g, gctx := errgroup.WithContext(ctx)
	for i, c := range m.Counties {
		files[i] = filepath.Join(tmp, c+".zip")
		g.Go(func() error { return bdot.Download(gctx, m.Client, fmt.Sprintf(m.BDOT, c), files[i]) })
	}
	if err := g.Wait(); err != nil {
		return err
	}
	for i, c := range m.Counties {
		add := func(layer, kind string, cols []string, f func(g geo.Geom, v []string) error) error {
			n, d, err := bdot.Layer(ctx, files[i], tmp, layer, cols, f)
			if err == nil && n == 0 {
				err = errors.New("pusta warstwa")
			}
			if err != nil {
				return fmt.Errorf("%s %s: %w", c, layer, err)
			}
			if kind != "powiat" {
				k := [2]string{SrcBDOT + kind, c}
				m.from[k], m.last[k] = [2]int{m.cnt[k], m.cnt[k]}, d
			}
			return nil
		}
		found := false
		err := errors.Join(
			add("ADJA_A", "powiat", []string{"RODZAJ", "NAZWA", "IDENTYFIKATORTERYTJEDNOSTKI"}, func(g geo.Geom, v []string) error {
				if v[0] != "powiat" || !strings.HasPrefix(v[2], c) {
					return nil
				}
				found = true
				m.area = append(m.area, g)
				return m.object(c, "powiat", c, v[1], "", "", "", g)
			}),
			add("SULN_L", "linia", []string{"RODZAJ", "KATEGORIAISTNIENIA"}, func(g geo.Geom, v []string) error {
				if !strings.Contains(v[0], "elektroenergetyczn") {
					return nil
				}
				return m.object(c, "linia", v[0], "", "", "", v[1], g)
			}),
			add("PTLZ_A", "las", []string{"RODZAJ", "KATEGORIA"}, func(g geo.Geom, v []string) error {
				return m.object(c, "las", v[0], v[1], "", "", "", g)
			}),
			add("SKJZ_L", "droga", []string{"KLASADROGI", "KATEGORIAZARZADZANIA", "ULICACECHA", "ULICANAZWA1", "ULICANAZWA2", "NUMERDROGI", "MATERIALNAWIERZCHNI", "SZEROKOSCNAWIERZCHNI", "KATEGORIAISTNIENIA"},
				func(g geo.Geom, v []string) error {
					kind := v[0]
					if v[1] != "" && !strings.Contains(kind, v[1]) {
						kind = strings.Trim(kind+", "+v[1], ", ")
					}
					name := strings.Join(strings.Fields(strings.Join([]string{v[2], v[4], v[3], v[5]}, " ")), " ")
					return m.object(c, "droga", kind, name, v[6], v[7], v[8], g)
				}),
		)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%s: brak granicy powiatu", c)
		}
		os.Remove(files[i])
	}
	return nil
}

func (m *importer) object(county, layer, kind, name, surface, width, state string, g geo.Geom) error {
	if g.Empty() {
		return nil
	}
	b := g.Encode()
	if !m.fresh(0, layer, kind, name, surface, width, state, string(b)) {
		return nil
	}
	nr, err := m.exec("INSERT INTO obiekty(warstwa,rodzaj,nazwa,nawierzchnia,szerokosc,stan,geom) VALUES (?,?,?,?,?,?,?)",
		layer, kind, name, surface, number(width), state, b)
	if err != nil {
		return err
	}
	m.cnt[[2]string{SrcBDOT + layer, county}]++
	return m.index("obiekty", nr, g.Box())
}

// ---- EGiB parcels and buildings

func (m *importer) egib(ctx context.Context, src, layer, idField string, store func(copy int, id string, f wfs.Feature) error) error {
	area := m.area[0].Box()
	for _, a := range m.area[1:] {
		b := a.Box()
		area = geo.Box{MinX: min(area.MinX, b.MinX), MinY: min(area.MinY, b.MinY), MaxX: max(area.MaxX, b.MaxX), MaxY: max(area.MaxY, b.MaxY)}
	}
	count := func() error {
		for _, c := range m.Counties {
			n, err := m.Client.Hits(ctx, wfs.Query{URL: m.EGIB, Layer: layer, Filter: wfs.BoxPrefixFilter("geom", area.Expand(5000), idField, c)})
			if err != nil {
				return err
			}
			m.from[[2]string{src, c}] = [2]int{n, n}
		}
		return nil
	}
	if err := count(); err != nil {
		return err
	}
	tiles := m.tiles(area)
	m.Log("%s: %d kafli", src, len(tiles))
	// The service sometimes drops objects or changes mid-way, hence a second pass.
	for pass := 1; ; pass++ {
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(m.Workers)
		for i, t := range tiles {
			g.Go(func() error {
				if (i+1)%200 == 0 {
					m.Log("%s: kafel %d z %d", src, i+1, len(tiles))
				}
				return m.tile(gctx, src, layer, idField, t, store)
			})
		}
		if err := g.Wait(); err != nil {
			return err
		}
		if err := count(); err != nil {
			return err
		}
		var diff []string
		for _, c := range m.Counties {
			k := [2]string{src, c}
			if m.cnt[k] != m.from[k][0] {
				diff = append(diff, fmt.Sprintf("%s: w usłudze %d, pobrano %d", c, m.from[k][0], m.cnt[k]))
			}
		}
		if diff == nil {
			return nil
		}
		msg := "liczby się nie zgadzają (" + strings.Join(diff, "; ") + ")"
		if pass == 2 {
			return errors.New(msg)
		}
		m.Log("%s: %s, powtarzam", src, msg)
		// Start clean: an object deleted or changed meanwhile must not stay.
		table := strings.TrimPrefix(layer, "ms:")
		if _, err := m.tx.ExecContext(ctx, "DELETE FROM "+table+"; DELETE FROM "+table+"_r"); err != nil {
			return err
		}
		clear(m.seen)
		for _, c := range m.Counties {
			delete(m.cnt, [2]string{src, c})
			delete(m.last, [2]string{src, c})
		}
	}
}

func (m *importer) tiles(area geo.Box) (out []geo.Box) {
	const margin = 300 // the two registers draw county borders slightly differently
	area = area.Expand(margin)
	for x := math.Floor(area.MinX/m.Tile) * m.Tile; x < area.MaxX; x += m.Tile {
		for y := math.Floor(area.MinY/m.Tile) * m.Tile; y < area.MaxY; y += m.Tile {
			t := geo.Box{MinX: x, MinY: y, MaxX: x + m.Tile, MaxY: y + m.Tile}
			sq := geo.Geom{Kind: geo.KindArea, Parts: []geo.Part{{Pts: []geo.Point{{X: x, Y: y}, {X: t.MaxX, Y: y}, {X: t.MaxX, Y: t.MaxY}, {X: x, Y: t.MaxY}, {X: x, Y: y}}}}}
			if slices.ContainsFunc(m.area, func(a geo.Geom) bool {
				return a.Box().Distance(t) <= margin && geo.Distance(sq, a) <= margin
			}) {
				out = append(out, t)
			}
		}
	}
	return out
}

func (m *importer) tile(ctx context.Context, src, layer, idField string, t geo.Box, store func(int, string, wfs.Feature) error) error {
	fs, err := m.Client.Page(ctx, wfs.Query{URL: m.EGIB, Layer: layer, Filter: wfs.BoxFilter("geom", t)})
	if err != nil {
		return err
	}
	if len(fs) >= wfs.PageLimit { // maybe cut off: ask for quarters instead
		if t.MaxX-t.MinX < 5 {
			return fmt.Errorf("ponad %d obiektów w jednym miejscu (%v)", wfs.PageLimit, t)
		}
		c := t.Center()
		for _, q := range []geo.Box{{MinX: t.MinX, MinY: t.MinY, MaxX: c.X, MaxY: c.Y}, {MinX: c.X, MinY: t.MinY, MaxX: t.MaxX, MaxY: c.Y},
			{MinX: t.MinX, MinY: c.Y, MaxX: c.X, MaxY: t.MaxY}, {MinX: c.X, MinY: c.Y, MaxX: t.MaxX, MaxY: t.MaxY}} {
			if err := m.tile(ctx, src, layer, idField, q, store); err != nil {
				return err
			}
		}
		return nil
	}
	copies := map[string]int{}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range fs {
		id := f.Props[idField]
		if m.county(id) == "" {
			continue // a neighbouring county
		}
		if f.Geom.Empty() {
			return fmt.Errorf("%s bez geometrii", id)
		}
		sum := content(f)
		copies[sum]++
		if !m.fresh(copies[sum], src, sum) {
			continue
		}
		if err := store(copies[sum], id, f); err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
		k := [2]string{src, m.county(id)}
		m.cnt[k]++
		m.last[k] = max(m.last[k], day(f.Props["DATA"]))
	}
	return nil
}

// content identifies an object seen in several tiles. The gml:id is left out: the
// service numbers repeated ids within one response.
func content(f wfs.Feature) string {
	keys := make([]string, 0, len(f.Props))
	for k := range f.Props {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	h := sha256.New()
	fmt.Fprintf(h, "%q", f.Geom.Encode())
	for _, k := range keys {
		fmt.Fprintf(h, "%q%q", k, f.Props[k])
	}
	return string(h.Sum(nil))
}

func (m *importer) parcel(_ int, id string, f wfs.Feature) error {
	p := f.Props
	precinct := id
	// Some counties put a map sheet between the precinct and the number: 141801_1.0001.AR_1.12
	if s := strings.SplitN(id, ".", 3); len(s) == 3 {
		precinct = s[0] + "." + s[1]
	}
	nr, ok := m.obr[precinct]
	if !ok {
		var err error
		if nr, err = m.exec("INSERT INTO obreby(id,powiat,gmina,nazwa,gmina_norm,nazwa_norm) VALUES (?,?,?,?,?,?)", precinct, m.county(id),
			p["NAZWA_GMINY"], p["NAZWA_OBREBU"], normalize(p["NAZWA_GMINY"]), normalize(p["NAZWA_OBREBU"])); err != nil {
			return err
		}
		m.obr[precinct] = nr
	}
	var area any
	if v, ok := number(p["POLE_EWIDENYJNE"]).(float64); ok {
		area = math.Round(v*1e6) / 100 // hectares to m²
	}
	w, l := f.Geom.Dimensions()
	n, err := m.exec("INSERT INTO dzialki(id,obreb,numer,pow_ewid,pow_geom,szer,dl,klasy,grupa,data,geom) VALUES (?,?,?,?,?,?,?,?,?,?,?)",
		id, nr, p["NUMER_DZIALKI"], area, round1(f.Geom.Area()), round1(w), round1(l), p["KLASOUZYTKI_EGIB"], p["GRUPA_REJESTROWA"], day(p["DATA"]), f.Geom.Encode())
	if err != nil {
		return err
	}
	return m.index("dzialki", n, f.Geom.Box())
}

func (m *importer) building(_ int, id string, f wfs.Feature) error {
	p := f.Props
	n, err := m.exec("INSERT INTO budynki(id,rodzaj,kond_nad,kond_pod,pow,geom) VALUES (?,?,?,?,?,?)",
		id, p["RODZAJ"], number(p["KONDYGNACJE_NADZIEMNE"]), number(p["KONDYGNACJE_PODZIEMNE"]), round1(f.Geom.Area()), f.Geom.Encode())
	if err != nil {
		return err
	}
	return m.index("budynki", n, f.Geom.Box())
}

// ---- prices

// Without a spatial condition the price service counts objects it then never
// returns. This box covers all of Mazowsze and makes the counts match.
var priceBox = geo.Box{MinX: 550000, MinY: 400000, MaxX: 720000, MaxY: 550000}

func (m *importer) prices(ctx context.Context) error {
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(m.Workers)
	for _, layer := range []string{"dzialki", "budynki", "lokale"} {
		for _, c := range m.Counties {
			g.Go(func() error {
				q := wfs.Query{URL: m.RCN, Layer: "ms:" + layer, Filter: wfs.PrefixFilter("TERYT", c)}
				total, err := m.Client.Hits(ctx, q)
				if err != nil {
					return err
				}
				q.Filter, q.SortBy = wfs.BoxPrefixFilter("GEOMETRIA", priceBox, "TERYT", c), "gid ASC"
				avail, err := m.Client.Hits(ctx, q)
				if err != nil {
					return err
				}
				key := [2]string{SrcPrices + layer, c}
				for q.Start = 0; q.Start < avail; q.Start += wfs.PageLimit {
					fs, err := m.Client.Page(ctx, q)
					if err != nil {
						return err
					}
					if err := m.storePrices(layer, c, key, fs); err != nil {
						return err
					}
				}
				m.mu.Lock()
				defer m.mu.Unlock()
				m.from[key] = [2]int{total, avail}
				if avail > 0 && !m.share[key] {
					return fmt.Errorf("%s %s: usługa nie podaje już pola NIER_UDZIAL", layer, c)
				}
				if m.cnt[key] != avail {
					return fmt.Errorf("%s %s: do pobrania %d, pobrano %d", layer, c, avail, m.cnt[key])
				}
				return nil
			})
		}
	}
	return g.Wait()
}

func (m *importer) storePrices(layer, county string, key [2]string, fs []wfs.Feature) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range fs {
		if !strings.HasPrefix(f.Props["TERYT"], county) || !m.fresh(0, layer, f.Props["gid"]) {
			continue
		}
		if _, ok := f.Props["NIER_UDZIAL"]; ok {
			m.share[key] = true
		}
		// Only the fields named here are kept: the seller, the buyer, the notary
		// and the document number never reach the database.
		p := func(k string) string { s, _ := kw.Redact(f.Props[k]); return s }
		prefix := map[string]string{"dzialki": "DZI_", "budynki": "BUD_", "lokale": "LOK_"}[layer]
		id, kind, area := "DZI_ID_DZIALKI", "DZI_SPOSOB_UZYT", "DZI_POW_EWID"
		switch layer {
		case "budynki":
			id, kind, area = "BUD_ID_BUDYNKU", "BUD_RODZAJ", "BUD_POW_UZYT"
		case "lokale":
			id, kind, area = "LOK_ID_LOKALU", "LOK_FUNKCJA", "LOK_POW_UZYT"
		}
		nr, err := m.exec(`INSERT INTO ceny(warstwa,gid,powiat,transakcja,rodzaj_trans,rynek,data,cena_trans,nier_rodzaj,nier_prawo,nier_udzial,
			udzial,nier_pow,nier_cena,obiekt,przeznaczenie,rodzaj,pow,cena,izby,kondygnacja,adres) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			layer, p("gid"), county, p("TRAN_LOKALNY_ID_IIP"), p("TRAN_RODZAJ_TRANS"), p("TRAN_RODZAJ_RYNKU"), day(p("DOK_DATA")), number(p("TRAN_CENA_BRUTTO")),
			p("NIER_RODZAJ"), p("NIER_PRAWO"), p("NIER_UDZIAL"), saleShare(layer, f.Props["NIER_UDZIAL"], f.Props["NIER_OPIS"]),
			number(p("NIER_POW_GRUNTU")), number(p("NIER_CENA_BRUTTO")), p(id), p("DZI_PRZEZN_WMPZP"), p(kind), number(p(area)), number(p(prefix+"CENA_BRUTTO")),
			number(p("LOK_LICZBA_IZB")), p("LOK_NR_KOND"), address(p(prefix+"ADRES")))
		if err != nil {
			return err
		}
		if !f.Geom.Empty() {
			c := f.Geom.Centroid()
			if err := m.index("ceny", nr, geo.Box{MinX: c.X, MinY: c.Y, MaxX: c.X, MaxY: c.Y}); err != nil {
				return err
			}
		}
		m.cnt[key]++
		if d := day(p("DOK_DATA")); d <= time.Now().Format(time.DateOnly) {
			m.last[key] = max(m.last[key], d)
		}
	}
	return nil
}

// ---- final check

func (m *importer) check(ctx context.Context) error {
	prev, err := previous(ctx, filepath.Join(m.Dir, FileName))
	if err != nil && !m.Force {
		return fmt.Errorf("nie da się porównać z obecnym plikiem (użyj -force, żeby go zastąpić): %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for k, from := range m.from {
		n := m.cnt[k]
		if n == 0 && (!strings.HasPrefix(k[0], SrcPrices) || k[0] == SrcPrices+"dzialki") {
			return fmt.Errorf("%s %s: zero obiektów", k[0], k[1])
		}
		if was := prev[k]; !m.Force && was >= 100 && n*10 < was*9 {
			return fmt.Errorf("%s %s: spadek z %d do %d (użyj -force, jeśli to prawda)", k[0], k[1], was, n)
		}
		if _, err := m.exec("INSERT INTO zrodla VALUES (?,?,?,?,?,?,?)", k[0], k[1], from[0], from[1], n, m.last[k], now); err != nil {
			return err
		}
		m.Log("%s %s: w usłudze %d, dostępne %d, zapisane %d, dane do %s", k[0], k[1], from[0], from[1], n, m.last[k])
	}
	return nil
}

// partial lists counties where the price service counts more than it hands out.
func (m *importer) partial() map[string]bool {
	out := map[string]bool{}
	for k, n := range m.from {
		if strings.HasPrefix(k[0], SrcPrices) && n[1] < n[0] {
			out[k[1]] = true
		}
	}
	return out
}

// previous reads the counts of the file in use, also one with an older schema.
func previous(ctx context.Context, path string) (map[[2]string]int, error) {
	prev := map[[2]string]int{}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return prev, nil
	}
	db, err := open(path, "mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, "SELECT zrodlo,powiat,zapisane FROM zrodla")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k [2]string
		var n int
		if err := rows.Scan(&k[0], &k[1], &n); err != nil {
			return nil, err
		}
		prev[k] = n
	}
	return prev, rows.Err()
}

// ---- values

// number returns a float64, or nil when the text is not a number.
func number(s string) any {
	v, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(s), ",", "."), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return v
}

func day(s string) string {
	if len(s) >= 10 {
		if _, err := time.Parse(time.DateOnly, s[:10]); err == nil {
			return s[:10]
		}
	}
	return ""
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// address turns "MSC:Piaseczno;UL:Leśna;NR_PORZ:3" into "Piaseczno, Leśna 3".
func address(s string) string {
	v := map[string]string{}
	for _, p := range strings.Split(s, ";") {
		k, x, _ := strings.Cut(p, ":")
		v[strings.TrimSpace(k)] = strings.TrimSpace(x)
	}
	street := strings.TrimSpace(v["UL"] + " " + v["NR_PORZ"])
	return strings.Trim(v["MSC"]+", "+street, ", ")
}
