// Package mapy builds and queries mapy.db: parcels, buildings, BDOT10k objects
// and transaction prices. The file holds only public data and can be rebuilt.
package mapy

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// SchemaVersion is stored in PRAGMA user_version; the server refuses other files.
const SchemaVersion = 2

const schema = `
CREATE TABLE zrodla (
  zrodlo TEXT NOT NULL, powiat TEXT NOT NULL,
  w_usludze INTEGER NOT NULL,  -- how many the service says exist
  dostepne INTEGER NOT NULL,   -- how many the service actually hands out
  zapisane INTEGER NOT NULL,
  data_danych TEXT NOT NULL, pobrano TEXT NOT NULL,
  PRIMARY KEY (zrodlo, powiat)
) WITHOUT ROWID;
CREATE TABLE obreby (
  nr INTEGER PRIMARY KEY, id TEXT NOT NULL UNIQUE, powiat TEXT NOT NULL,
  gmina TEXT NOT NULL, nazwa TEXT NOT NULL, gmina_norm TEXT NOT NULL, nazwa_norm TEXT NOT NULL
);
CREATE TABLE dzialki (
  nr INTEGER PRIMARY KEY, id TEXT NOT NULL, obreb INTEGER NOT NULL, numer TEXT NOT NULL,
  pow_ewid REAL, pow_geom REAL NOT NULL, szer REAL NOT NULL, dl REAL NOT NULL,
  klasy TEXT NOT NULL, grupa TEXT NOT NULL, data TEXT NOT NULL, geom BLOB NOT NULL
);
CREATE VIRTUAL TABLE dzialki_r USING rtree(nr, x0, x1, y0, y1);
CREATE TABLE budynki (
  nr INTEGER PRIMARY KEY, id TEXT NOT NULL, rodzaj TEXT NOT NULL, kond_nad INTEGER, kond_pod INTEGER,
  pow REAL NOT NULL, geom BLOB NOT NULL
);
CREATE VIRTUAL TABLE budynki_r USING rtree(nr, x0, x1, y0, y1);
CREATE TABLE obiekty (
  nr INTEGER PRIMARY KEY, warstwa TEXT NOT NULL, rodzaj TEXT NOT NULL, nazwa TEXT NOT NULL,
  nawierzchnia TEXT NOT NULL, szerokosc REAL, stan TEXT NOT NULL, geom BLOB NOT NULL
);
CREATE VIRTUAL TABLE obiekty_r USING rtree(nr, x0, x1, y0, y1);
CREATE TABLE ceny (
  nr INTEGER PRIMARY KEY, warstwa TEXT NOT NULL, gid TEXT NOT NULL, powiat TEXT NOT NULL,
  transakcja TEXT NOT NULL, rodzaj_trans TEXT NOT NULL, rynek TEXT NOT NULL, data TEXT NOT NULL,
  cena_trans REAL, nier_rodzaj TEXT NOT NULL, nier_prawo TEXT NOT NULL, nier_udzial TEXT NOT NULL,
  udzial TEXT NOT NULL, nier_pow REAL, nier_cena REAL,
  obiekt TEXT NOT NULL, przeznaczenie TEXT NOT NULL, rodzaj TEXT NOT NULL, pow REAL, cena REAL,
  izby INTEGER, kondygnacja TEXT NOT NULL, adres TEXT NOT NULL,
  pow_m2 REAL, cena_m2 REAL, uwaga TEXT NOT NULL DEFAULT ''
);
CREATE VIRTUAL TABLE ceny_r USING rtree(nr, x0, x1, y0, y1);
`

// Indexes are created after loading, which is much faster.
const indexes = `
CREATE INDEX dzialki_id ON dzialki(id);
CREATE INDEX dzialki_obreb ON dzialki(obreb, pow_ewid);
CREATE INDEX dzialki_pow ON dzialki(pow_ewid);
CREATE INDEX ceny_transakcja ON ceny(transakcja);
CREATE INDEX ceny_obiekt ON ceny(obiekt);
ANALYZE;
`

func open(path, query string) (*sql.DB, error) {
	path, err := filepath.Abs(path) // file: URLs need absolute paths
	if err != nil {
		return nil, err
	}
	return sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: query}).String())
}

var diacritics = strings.NewReplacer("ą", "a", "ć", "c", "ę", "e", "ł", "l", "ń", "n", "ó", "o", "ś", "s", "ź", "z", "ż", "z", "-", " ", "_", " ")

// normalize makes place names comparable regardless of case and Polish letters.
func normalize(s string) string {
	return strings.Join(strings.Fields(diacritics.Replace(strings.ToLower(s))), " ")
}
