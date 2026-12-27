package bdot_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mjasion/balena-home/dzialki/internal/atrapa"
	"github.com/mjasion/balena-home/dzialki/internal/bdot"
	"github.com/mjasion/balena-home/dzialki/internal/geo"
	"github.com/mjasion/balena-home/dzialki/internal/wfs"
)

func TestLayer(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	c := &wfs.Client{HTTP: http.DefaultClient, Backoff: time.Microsecond, Log: t.Logf}
	path := filepath.Join(dir, "a.zip")
	if err := bdot.Download(ctx, c, atrapa.New(t).URL+"/bdot/1418.zip", path); err != nil {
		t.Fatal(err)
	}
	var names []string
	n, date, err := bdot.Layer(ctx, path, dir, "ADJA_A", []string{"RODZAJ", "NAZWA"}, func(g geo.Geom, v []string) error {
		names = append(names, v[1])
		return nil
	})
	if err != nil || n != 2 || date != "2026-03-10" || strings.Join(names, ",") != "testowy,Testowo" {
		t.Error(n, date, names, err)
	}
	if _, _, err := bdot.Layer(ctx, path, dir, "XXXX_A", nil, nil); err == nil || !strings.Contains(err.Error(), "brak warstwy") {
		t.Errorf("missing layer: %v", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Errorf("left behind: %v", left)
	}
}
