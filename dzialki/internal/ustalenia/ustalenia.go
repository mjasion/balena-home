// Package ustalenia stores our own notes: zoning (MPZP) findings and finished
// analyses. Unlike mapy.db this file cannot be rebuilt, so nothing is ever
// overwritten: every save adds a version.
package ustalenia

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/mjasion/balena-home/dzialki/internal/kw"
	_ "modernc.org/sqlite"
)

const FileName = "ustalenia.db"

// migrations[i] brings the file from user_version i to i+1. Never edit an entry.
var migrations = []string{`
CREATE TABLE mpzp (
  nr INTEGER PRIMARY KEY, dzialka TEXT NOT NULL, status TEXT NOT NULL,
  uchwala TEXT NOT NULL, strefa TEXT NOT NULL, przeznaczenie TEXT NOT NULL, zabudowa TEXT NOT NULL,
  wysokosc TEXT NOT NULL, min_dzialka TEXT NOT NULL, uwagi TEXT NOT NULL,
  link TEXT NOT NULL, data_sprawdzenia TEXT NOT NULL, zapisano TEXT NOT NULL
);
CREATE INDEX mpzp_dzialka ON mpzp(dzialka, nr);
CREATE TABLE analizy (
  nr INTEGER PRIMARY KEY, dzialka TEXT NOT NULL, tytul TEXT NOT NULL, ocena TEXT NOT NULL,
  tresc TEXT NOT NULL, link TEXT NOT NULL, zapisano TEXT NOT NULL
);
CREATE INDEX analizy_dzialka ON analizy(dzialka, nr);
`}

type DB struct{ db *sql.DB }

func dsn(path, q string) string {
	return (&url.URL{Scheme: "file", Path: path, RawQuery: q}).String()
}

// Open creates the file if needed and migrates it to the current version.
func Open(ctx context.Context, path string) (*DB, error) {
	path, err := filepath.Abs(path) // file: URLs need absolute paths
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn(path, "_pragma=busy_timeout(5000)&_pragma=journal_mode(wal)&_pragma=synchronous(full)&_txlock=immediate"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(2)
	if err := migrate(ctx, db); err != nil {
		db.Close()
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return &DB{db}, nil
}

func migrate(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var v int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v > len(migrations) {
		return fmt.Errorf("plik ma nowszą wersję (%d) niż program (%d)", v, len(migrations))
	}
	if v == len(migrations) {
		return nil
	}
	for _, m := range migrations[v:] {
		if _, err := tx.ExecContext(ctx, m); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", len(migrations))); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) Close() error { return d.db.Close() }

// Copy writes a consistent snapshot, safe while the server is writing.
func Copy(ctx context.Context, src, dst string) error {
	src, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	if dst, err = filepath.Abs(dst); err != nil {
		return err
	}
	if _, err := os.Stat(src); err != nil {
		return err
	}
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("%s już istnieje", dst)
	}
	db, err := sql.Open("sqlite", dsn(src, "_pragma=busy_timeout(5000)"))
	if err != nil {
		return err
	}
	defer db.Close()
	tmp := dst + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	defer os.Remove(tmp)
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", tmp); err != nil {
		return err
	}
	c, err := sql.Open("sqlite", dsn(tmp, "mode=ro"))
	if err != nil {
		return err
	}
	var ok string
	err = c.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&ok)
	c.Close()
	if err != nil {
		return fmt.Errorf("nie da się sprawdzić kopii: %w", err)
	}
	if ok != "ok" {
		return fmt.Errorf("kopia uszkodzona: %s", ok)
	}
	f, err := os.Open(tmp)
	if err != nil {
		return err
	}
	err = f.Sync()
	f.Close()
	if err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

type MPZP struct {
	Nr      int64  `json:"wersja"`
	Parcel  string `json:"dzialka"`
	Status  string `json:"status"`
	Act     string `json:"uchwala,omitempty"`
	Zone    string `json:"strefa,omitempty"`
	Purpose string `json:"przeznaczenie,omitempty"`
	Build   string `json:"zabudowa,omitempty"`
	Height  string `json:"wysokosc,omitempty"`
	MinPlot string `json:"minimalna_dzialka,omitempty"`
	Notes   string `json:"uwagi,omitempty"`
	Link    string `json:"link"`
	Checked string `json:"data_sprawdzenia"`
	Saved   string `json:"zapisano"`
}

type Analysis struct {
	Nr      int64  `json:"wersja"`
	Parcel  string `json:"dzialka"`
	Title   string `json:"tytul"`
	Verdict string `json:"ocena,omitempty"`
	Text    string `json:"tresc,omitempty"`
	Link    string `json:"link,omitempty"`
	Saved   string `json:"zapisano"`
}

// clean removes land register numbers from every field and counts them.
func clean(fields ...*string) (n int) {
	for _, f := range fields {
		s, k := kw.Redact(*f)
		*f, n = s, n+k
	}
	return n
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

func (d *DB) SaveMPZP(ctx context.Context, m *MPZP) (redacted int, err error) {
	redacted = clean(&m.Act, &m.Zone, &m.Purpose, &m.Build, &m.Height, &m.MinPlot, &m.Notes, &m.Link)
	m.Saved = now()
	r, err := d.db.ExecContext(ctx, `INSERT INTO mpzp(dzialka,status,uchwala,strefa,przeznaczenie,zabudowa,wysokosc,min_dzialka,uwagi,link,data_sprawdzenia,zapisano)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, m.Parcel, m.Status, m.Act, m.Zone, m.Purpose, m.Build, m.Height, m.MinPlot, m.Notes, m.Link, m.Checked, m.Saved)
	if err == nil {
		m.Nr, err = r.LastInsertId()
	}
	return redacted, err
}

func (d *DB) SaveAnalysis(ctx context.Context, a *Analysis) (redacted int, err error) {
	redacted = clean(&a.Title, &a.Verdict, &a.Text, &a.Link)
	a.Saved = now()
	r, err := d.db.ExecContext(ctx, "INSERT INTO analizy(dzialka,tytul,ocena,tresc,link,zapisano) VALUES (?,?,?,?,?,?)", a.Parcel, a.Title, a.Verdict, a.Text, a.Link, a.Saved)
	if err == nil {
		a.Nr, err = r.LastInsertId()
	}
	return redacted, err
}

// MPZPs returns findings for one parcel, newest first; or, without a parcel,
// the newest finding of every parcel.
func (d *DB) MPZPs(ctx context.Context, parcel string, limit int) ([]MPZP, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT nr,dzialka,status,uchwala,strefa,przeznaczenie,zabudowa,wysokosc,min_dzialka,uwagi,link,data_sprawdzenia,zapisano FROM mpzp
		WHERE CASE WHEN ?1='' THEN nr IN (SELECT max(nr) FROM mpzp GROUP BY dzialka) ELSE dzialka=?1 END ORDER BY nr DESC LIMIT ?2`, parcel, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MPZP{}
	for rows.Next() {
		var m MPZP
		if err := rows.Scan(&m.Nr, &m.Parcel, &m.Status, &m.Act, &m.Zone, &m.Purpose, &m.Build, &m.Height, &m.MinPlot, &m.Notes, &m.Link, &m.Checked, &m.Saved); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Analyses lists analyses, newest first, without their text unless full is set.
func (d *DB) Analyses(ctx context.Context, parcel string, nr int64, full bool, limit int) ([]Analysis, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT nr,dzialka,tytul,ocena,CASE WHEN ?3 THEN tresc ELSE '' END,link,zapisano FROM analizy
		WHERE (?1='' OR dzialka=?1) AND (?2=0 OR nr=?2) ORDER BY nr DESC LIMIT ?4`, parcel, nr, full, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Analysis{}
	for rows.Next() {
		var a Analysis
		if err := rows.Scan(&a.Nr, &a.Parcel, &a.Title, &a.Verdict, &a.Text, &a.Link, &a.Saved); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
