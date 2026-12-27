package mapy_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mjasion/balena-home/dzialki/internal/atrapa"
	"github.com/mjasion/balena-home/dzialki/internal/mapy"
	"github.com/mjasion/balena-home/dzialki/internal/wfs"
)

func config(t *testing.T, f *atrapa.Fake, dir string) mapy.Config {
	c := mapy.DefaultConfig()
	c.Dir, c.EGIB, c.RCN, c.BDOT = dir, f.URL+"/egib", f.URL+"/rcn", f.URL+"/bdot/%s.zip"
	c.Counties, c.Log = []string{atrapa.County}, t.Logf
	c.Client = &wfs.Client{HTTP: http.DefaultClient, Backoff: time.Microsecond, Log: func(string, ...any) {}}
	return c
}

// imported returns an open database made by a complete import.
func imported(t *testing.T) (*atrapa.Fake, string, *mapy.DB) {
	t.Helper()
	f, dir := atrapa.New(t), t.TempDir()
	if err := mapy.Import(context.Background(), config(t, f, dir)); err != nil {
		t.Fatal(err)
	}
	db, err := mapy.Open(filepath.Join(dir, mapy.FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return f, dir, db
}

func TestImport(t *testing.T) {
	t.Parallel()
	_, dir, db := imported(t)
	src, err := db.Sources(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][3]int{}
	for _, s := range src {
		got[s.Source] = [3]int{s.Total, s.Avail, s.Stored}
	}
	for k, want := range map[string][3]int{
		"egib_dzialki": {atrapa.Parcels, atrapa.Parcels, atrapa.Parcels}, "egib_budynki": {3, 3, 3},
		"rcn_dzialki": {3, 3, 3}, "rcn_budynki": {1, 1, 1}, "rcn_lokale": {2, 1, 1},
	} {
		if got[k] != want {
			t.Errorf("%s: %v, want %v", k, got[k], want)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, mapy.FileName))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"Tajny", "WA5M", "00012345"} {
		if bytes.Contains(b, []byte(secret)) {
			t.Errorf("the file contains %q", secret)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "import-*")); left != nil {
		t.Errorf("left behind: %v", left)
	}
}

func TestFailedImportKeepsOldFile(t *testing.T) {
	t.Parallel()
	f, dir, _ := imported(t)
	path := filepath.Join(dir, mapy.FileName)
	before, _ := os.ReadFile(path)
	isHits := func(q url.Values) bool { return q.Get("RESULTTYPE") == "hits" }
	for name, c := range map[string]struct {
		want string
		hook func(w http.ResponseWriter, p string, q url.Values) bool
		edit func([]atrapa.Object) []atrapa.Object
	}{
		"service down": {"budynki", func(w http.ResponseWriter, p string, q url.Values) bool {
			if q.Get("TYPENAMES") != "ms:budynki" || p != "egib" || isHits(q) {
				return false
			}
			w.WriteHeader(http.StatusBadGateway)
			return true
		}, nil},
		// An empty answer looks valid, only the final count gives it away.
		"tile lost": {"liczby się nie zgadzają", func(w http.ResponseWriter, p string, q url.Values) bool {
			if p != "egib" || isHits(q) || !strings.Contains(q.Get("FILTER"), "Corner>460000.000 640000.000<") {
				return false
			}
			w.Write([]byte(`<FeatureCollection numberMatched="unknown" numberReturned="0"></FeatureCollection>`))
			return true
		}, nil},
		"big drop": {"spadek z", nil, func(o []atrapa.Object) []atrapa.Object { return o[:800] }},
	} {
		t.Run(name, func(t *testing.T) {
			f.Hook(c.hook)
			if c.edit != nil {
				f.Edit("egib/dzialki", c.edit)
			}
			err := mapy.Import(context.Background(), config(t, f, dir))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want %q", err, c.want)
			}
			if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
				t.Error("the working file changed")
			}
			if left, _ := filepath.Glob(filepath.Join(dir, "import-*")); left != nil {
				t.Errorf("left behind: %v", left)
			}
		})
	}
	f.Hook(nil)
	f.Edit("egib/dzialki", func(o []atrapa.Object) []atrapa.Object { return o[:min(800, len(o))] })
	c := config(t, f, dir)
	c.Force = true
	if err := mapy.Import(context.Background(), c); err != nil {
		t.Errorf("forced import: %v", err)
	}
}

func TestImportRelativeDir(t *testing.T) {
	f := atrapa.New(t)
	t.Chdir(t.TempDir())
	if err := mapy.Import(context.Background(), config(t, f, ".")); err != nil {
		t.Fatal(err)
	}
	db, err := mapy.Open(mapy.FileName)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
}

func TestImportWithoutLines(t *testing.T) {
	t.Parallel()
	f := atrapa.New(t)
	f.NoPowerLines(t)
	err := mapy.Import(context.Background(), config(t, f, t.TempDir()))
	if err == nil || !strings.Contains(err.Error(), "bdot10k_linia") {
		t.Errorf("a layer without a single stored object must fail: %v", err)
	}
}

// The first pass loses a tile, the second one gets everything: nothing may be left twice.
func TestSecondPass(t *testing.T) {
	t.Parallel()
	f, dir := atrapa.New(t), t.TempDir()
	lost := false
	f.Hook(func(w http.ResponseWriter, p string, q url.Values) bool {
		if lost || p != "egib" || q.Get("TYPENAMES") != "ms:dzialki" || q.Get("RESULTTYPE") == "hits" || !strings.Contains(q.Get("FILTER"), "Corner>460000.000 640000.000<") {
			return false
		}
		lost = true
		w.Write([]byte(`<FeatureCollection numberMatched="unknown" numberReturned="0"></FeatureCollection>`))
		return true
	})
	if err := mapy.Import(context.Background(), config(t, f, dir)); err != nil || !lost {
		t.Fatal(err, lost)
	}
	raw, err := sql.Open("sqlite", filepath.Join(dir, mapy.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, table := range []string{"dzialki", "dzialki_r"} {
		var n int
		if err := raw.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil || n != atrapa.Parcels {
			t.Errorf("%s: %d rows, %v", table, n, err)
		}
	}
}

// A file from an older version cannot be served, but a new import replaces it.
func TestOldSchema(t *testing.T) {
	t.Parallel()
	f, dir := atrapa.New(t), t.TempDir()
	path := filepath.Join(dir, mapy.FileName)
	c := config(t, f, dir)
	if err := mapy.Import(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("PRAGMA user_version=1"); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	if db, err := mapy.Open(path); err == nil {
		db.Close()
		t.Error("old schema accepted")
	}
	if err := mapy.Import(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	db, err := mapy.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
}

func TestOnlyOneImport(t *testing.T) {
	t.Parallel()
	f, dir := atrapa.New(t), t.TempDir()
	started, release := make(chan struct{}), make(chan struct{})
	first := true
	f.Hook(func(http.ResponseWriter, string, url.Values) bool {
		if first {
			first = false
			close(started)
			<-release
		}
		return false
	})
	done := make(chan error)
	go func() { done <- mapy.Import(context.Background(), config(t, f, dir)) }()
	<-started
	if err := mapy.Import(context.Background(), config(t, f, dir)); err == nil || !strings.Contains(err.Error(), "już trwa") {
		t.Errorf("second import: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func find(t *testing.T, db *mapy.DB, s mapy.Search) []string {
	t.Helper()
	if s.Limit == 0 {
		s.Limit = 50
	}
	r, err := db.Find(context.Background(), s)
	if err != nil {
		t.Fatalf("%+v: %v", s, err)
	}
	ids := []string{}
	for _, h := range r.Hits {
		ids = append(ids, h.ID)
	}
	return ids
}

func TestFind(t *testing.T) {
	t.Parallel()
	_, _, db := imported(t)
	for name, c := range map[string]struct {
		s    mapy.Search
		want []string
	}{
		"id":            {mapy.Search{ID: atrapa.WithSheet}, []string{atrapa.WithSheet}},
		"unknown id":    {mapy.Search{ID: "141804_4.0016.404"}, []string{}},
		"number":        {mapy.Search{Number: "12/4"}, []string{atrapa.East}},
		"exact name":    {mapy.Search{Precinct: "laki", Number: "12"}, []string{}},
		"partial name":  {mapy.Search{Precinct: "nowe"}, []string{atrapa.WithSheet}},
		"commune":       {mapy.Search{Commune: "miasto"}, []string{atrapa.WithSheet}},
		"area":          {mapy.Search{Area: 1020, Tolerance: 5}, []string{atrapa.WithSheet}},
		"area too far":  {mapy.Search{Area: 1100, Tolerance: 5}, []string{}},
		"unbuilt, near": {mapy.Search{NearID: atrapa.Main, Radius: 50, Unbuilt: true}, []string{atrapa.Corner, atrapa.Road}},
		"width":         {mapy.Search{NearID: atrapa.Main, Radius: 50, MinWidth: 30, Unbuilt: true}, []string{atrapa.Corner}},
	} {
		got := find(t, db, c.s)
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	for _, s := range []mapy.Search{{Commune: "Nigdzie"}, {Precinct: "Nigdzie"}, {NearID: "141804_4.0016.404", Radius: 10}} {
		s.Limit = 5
		if _, err := db.Find(context.Background(), s); err == nil {
			t.Errorf("%+v accepted", s)
		}
	}
	r, err := db.Find(context.Background(), mapy.Search{ID: atrapa.Main, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	h := r.Hits[0]
	if h.Area != 4000 || h.GeomArea != 4000 || h.Width != 40 || h.Length != 100 || !h.Built || h.Commune != "Testowo" || h.Precinct != "Łąki" {
		t.Errorf("%+v", h)
	}
	if ids := find(t, db, mapy.Search{Lat: h.Lat, Lon: h.Lon, Radius: 1}); !slices.Equal(ids, []string{atrapa.Main}) {
		t.Errorf("by coordinates: %v", ids)
	}
	if r, _ := db.Find(context.Background(), mapy.Search{Precinct: "Gęste", Limit: 3}); r.Found != atrapa.Dense || len(r.Hits) != 3 {
		t.Errorf("found %d, shown %d", r.Found, len(r.Hits))
	}
}

func TestReport(t *testing.T) {
	t.Parallel()
	_, _, db := imported(t)
	r, err := db.Report(context.Background(), atrapa.Main, 1000, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Neighbours) != 3 {
		t.Fatalf("neighbours %+v", r.Neighbours)
	}
	east, road, corner := r.Neighbours[0], r.Neighbours[1], r.Neighbours[2]
	if east.ID != atrapa.East || east.Border != 100 || east.Corner || !east.Built {
		t.Errorf("east %+v", east)
	}
	if road.ID != atrapa.Road || road.Border != 40 || !road.Road {
		t.Errorf("road %+v", road)
	}
	if corner.ID != atrapa.Corner || !corner.Corner {
		t.Errorf("corner %+v", corner)
	}
	if len(r.OnParcel) != 1 || *r.OnParcel[0].Floors != 2 || r.OnParcel[0].Share != 100 || r.OnParcel[0].Kind != "mieszkalny" {
		t.Errorf("on parcel %+v", r.OnParcel)
	}
	if r.NearCount != 1 || r.Near[0].Distance != 0 {
		t.Errorf("near %+v", r.Near)
	}
	if len(r.Roads) != 1 || r.Roads[0].Distance != 5 || r.Roads[0].Name != "ulica Leśna" || r.Roads[0].Width != 5.5 {
		t.Errorf("roads %+v", r.Roads)
	}
	if len(r.Lines) != 1 || r.Lines[0].Distance != 300 {
		t.Errorf("lines %+v", r.Lines)
	}
	if len(r.Forest) != 1 || r.ForestShare != 25 {
		t.Errorf("forest %+v %v", r.Forest, r.ForestShare)
	}
	land, other := r.Prices[0], r.Prices[1]
	if land.Count != 1 || land.Priced != 1 || land.Median != 200 || land.Nearest[0].Address != "Testowo, Leśna 3" {
		t.Errorf("prices %+v", land)
	}
	if other.Count != 2 || other.Priced+other.Unsure != 0 {
		t.Errorf("other land %+v", other)
	}
	for _, p := range other.Nearest {
		if p.PerM2 != 0 || p.Note == "" {
			t.Errorf("price per m² should be missing with a reason: %+v", p)
		}
	}
	// The register hides one flat, so the price of the whole transaction is not certain.
	if flats := r.Prices[3]; flats.Count != 1 || flats.Priced != 0 || flats.Unsure != 1 || flats.UnsureM != 12000 || flats.Nearest[0].Note == "" {
		t.Errorf("flats %+v", flats)
	}
	if all := strings.Join(r.Restrictions, "\n"); !strings.Contains(all, "Brak w bazie") || !strings.Contains(all, "poza powiatami") {
		t.Errorf("restrictions %s", all)
	}
	if _, err := db.Report(context.Background(), "141804_4.0016.404", 1000, 3); !errors.Is(err, mapy.ErrNotFound) {
		t.Errorf("unknown parcel: %v", err)
	}
}
