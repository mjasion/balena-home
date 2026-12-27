package mapy

import (
	"context"
	"database/sql"
	"math"
	"slices"
	"testing"
)

func TestSaleShare(t *testing.T) {
	for _, c := range []struct{ layer, share, text, want string }{
		{"dzialki", "1/1", "", shareWhole},
		{"dzialki", "2 / 2", "udział", shareWhole},
		{"dzialki", "1/4", "", sharePart},
		{"dzialki", "/", "", shareUnknown},
		{"dzialki", "", "sprzedaż udziału 1/8 w drodze", sharePart},
		{"lokale", "/", "lokal z udziałem 12/1000 w nieruchomości wspólnej", shareWhole},
		{"lokale", "/", "udział w częściach wspólnych budynku; sprzedaż udziału 1/2 w lokalu", sharePart},
		{"lokale", "/", "lokal na parterze", shareUnknown},
	} {
		if got := saleShare(c.layer, c.share, c.text); got != c.want {
			t.Errorf("%s %q %q: %s, want %s", c.layer, c.share, c.text, got, c.want)
		}
	}
}

func TestBuildable(t *testing.T) {
	for _, c := range []struct {
		zoning, use string
		want        bool
	}{
		{"budownictwoMieszkanioweJednorodzinne;terenRolniczy", "gruntyRolne", true},
		{"terenZabudowyUslugowej", "", true},
		{"decyzjaWarunkiZabudowy", "gruntyRolne", true},
		{"terenRolniczy", "gruntyZabudowaneIZurbanizowane", false},
		{"", "gruntyZabudowaneIZurbanizowane", true},
		{"brakMPZPLubWZ", "gruntyLesne", false},
		{"", "terenyKomunikacyjne", false},
	} {
		if got := buildable(Price{Zoning: c.zoning, Use: c.use}); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

// All amounts below are made up.
func TestDeal(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("CREATE TABLE c(nr INTEGER PRIMARY KEY,pow,cena,uwaga); INSERT INTO c(nr) VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	up, err := db.Prepare("UPDATE c SET pow=?,cena=?,uwaga=? WHERE nr=?")
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	f := func(v float64) sql.NullFloat64 { return sql.NullFloat64{Float64: v, Valid: v > 0} }
	for name, c := range map[string]struct {
		layer                              string
		area, price, nier, tran, nierPrice float64
		want                               float64 // 0: no price, but a reason
	}{
		"land":                     {"dzialki", 1000, 200000, 1000, 200000, 200000, 200},
		"net and gross":            {"dzialki", 1000, 123000, 1000, 100000, 100000, 123},
		"land, misplaced point":    {"dzialki", 1000, 20000000, 1000, 200000, 200000, 200},
		"property, misplaced":      {"dzialki", 1000, 0, 1000, 200000, 2000000, 200},
		"both misplaced":           {"dzialki", 1000, 2000000, 1000, 200000, 2000000, 200},
		"flat":                     {"lokale", 50, 500000, 0, 500000, 500000, 10000},
		"flat, misplaced point":    {"lokale", 50, 50000000, 0, 500000, 500000, 10000},
		"parking space in a hall":  {"lokale", 6000, 30000, 0, 30000, 30000, 0},
		"flat without other price": {"lokale", 50, 500000, 0, 0, 0, 10000},
	} {
		r := priceRow{nr: 1, layer: c.layer, county: "1418", tran: "t", nier: "n", whole: shareWhole, obj: "x",
			tranPrice: f(c.tran), nierArea: f(c.nier), nierPrice: f(c.nierPrice), area: f(c.area), price: f(c.price), egib: f(c.area)}
		if err := deal(ctx, up, []priceRow{r}, map[string]float64{"1418": 1}, nil); err != nil {
			t.Fatal(err)
		}
		var got float64
		var note string
		if err := db.QueryRow("SELECT COALESCE(cena,0),uwaga FROM c").Scan(&got, &note); err != nil {
			t.Fatal(err)
		}
		if math.Abs(got-c.want) > 0.01 || (note == "") != (c.want > 0) {
			t.Errorf("%s: %v %q, want %v", name, got, note, c.want)
		}
	}
}

func TestOnePerDeal(t *testing.T) {
	got := onePerDeal([]Price{
		{tran: "a", Parcel: "1", Note: "cena za udział"}, {tran: "b", Parcel: "2", PerM2: 5}, {tran: "a", Parcel: "3", PerM2: 7, Note: "niepewna"},
		{tran: "a", Parcel: "4", PerM2: 9}, {tran: "a", Parcel: "5", PerM2: 8}, {tran: "b", Parcel: "6", PerM2: 6}, {tran: "c", Parcel: "7"},
	})
	var ids []string
	for _, x := range got {
		ids = append(ids, x.Parcel)
	}
	if !slices.Equal(ids, []string{"2", "4", "7"}) {
		t.Errorf("%v", ids)
	}
}

func TestPrecincts(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE obreby(nr,id,gmina,nazwa,gmina_norm,nazwa_norm);
		INSERT INTO obreby VALUES (1,'149901_4.0002','A','2','a','2'),(2,'149901_4.0012','A','12','a','12'),
			(3,'149901_5.0002','A','Wieś','a','wies'),(4,'149901_5.0022','A','Nowa Wieś','a','nowa wies')`); err != nil {
		t.Fatal(err)
	}
	d := &DB{db: db}
	for ask, want := range map[string][]int64{"2": {1, 3}, "0002": {1, 3}, "12": {2}, "wieś": {3}, "nowa": {4}, "149901_5.0022": {4}, "": {1, 2, 3, 4}} {
		got, err := d.precincts(context.Background(), "a", ask)
		slices.Sort(got)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: %v %v, want %v", ask, got, err, want)
		}
	}
}
