// Package bdot reads the BDOT10k county archives: a zip with one GeoPackage per layer.
package bdot

import (
	"archive/zip"
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mjasion/balena-home/dzialki/internal/geo"
	"github.com/mjasion/balena-home/dzialki/internal/wfs"
	_ "modernc.org/sqlite"
)

const maxArchive, maxLayer = 512 << 20, 1 << 30

// Download saves the archive to path.
func Download(ctx context.Context, c *wfs.Client, src, path string) error {
	return c.Retry(ctx, "archiwum "+filepath.Base(src), func() error {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; wfs-import)")
		res, err := c.HTTP.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if err := wfs.StatusError(res.StatusCode); err != nil {
			return err
		}
		return save(path, res.Body, maxArchive)
	})
}

func save(path string, r io.Reader, limit int64) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r, limit+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > limit {
		err = fmt.Errorf("%s: przekroczony limit rozmiaru", filepath.Base(path))
	}
	return err
}

// Layer extracts one layer (e.g. "SULN_L") to dir and calls f for every row.
// It returns the number of rows and the modification date inside the archive.
func Layer(ctx context.Context, archive, dir, layer string, cols []string, f func(geo.Geom, []string) error) (n int, date string, err error) {
	z, err := zip.OpenReader(archive)
	if err != nil {
		return 0, "", err
	}
	defer z.Close()
	var entry *zip.File
	for _, e := range z.File {
		if strings.HasSuffix(e.Name, "__OT_"+layer+".gpkg") {
			entry = e
		}
	}
	if entry == nil {
		return 0, "", fmt.Errorf("w archiwum brak warstwy %s", layer)
	}
	date = entry.Modified.Format(time.DateOnly)
	path, err := filepath.Abs(filepath.Join(dir, "warstwa.gpkg")) // file: URLs need absolute paths
	if err != nil {
		return 0, "", err
	}
	r, err := entry.Open()
	if err != nil {
		return 0, "", err
	}
	defer os.Remove(path)
	err = save(path, r, maxLayer)
	r.Close()
	if err != nil {
		return 0, "", err
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1"}).String())
	if err != nil {
		return 0, "", err
	}
	defer db.Close()
	q := "SELECT geometria"
	for _, c := range cols {
		q += fmt.Sprintf(`, COALESCE(CAST("%s" AS TEXT), '')`, c)
	}
	rows, err := db.QueryContext(ctx, q+` FROM "OT_`+layer+`"`)
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var blob []byte
		vals := make([]string, len(cols))
		dst := []any{&blob}
		for i := range vals {
			dst = append(dst, &vals[i])
		}
		if err := rows.Scan(dst...); err != nil {
			return n, date, err
		}
		g, err := geo.FromGeoPackage(blob)
		if err != nil {
			return n, date, fmt.Errorf("%s: %w", layer, err)
		}
		if err := f(g, vals); err != nil {
			return n, date, err
		}
		n++
	}
	return n, date, rows.Err()
}
