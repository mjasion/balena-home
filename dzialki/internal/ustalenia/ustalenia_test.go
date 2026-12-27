package ustalenia

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVersionsReopenAndCopy(t *testing.T) {
	ctx, path := context.Background(), filepath.Join(t.TempDir(), "dir with space", FileName)
	if _, err := Open(ctx, path); err == nil {
		t.Fatal("opened a file in a missing directory")
	}
	path = filepath.Join(t.TempDir(), FileName)
	d, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, zone := range []string{"MN1", "MN2"} {
		if _, err := d.SaveMPZP(ctx, &MPZP{Parcel: "a", Status: "plan", Zone: zone}); err != nil {
			t.Fatal(err)
		}
	}
	n, err := d.SaveAnalysis(ctx, &Analysis{Parcel: "a", Title: "t", Text: "KW WA1I/00012345/6 w porządku"})
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	dst := filepath.Join(t.TempDir(), "kopia.db")
	if err := Copy(ctx, path, dst); err != nil { // while the original is open
		t.Fatal(err)
	}
	if err := Copy(ctx, path, dst); err == nil {
		t.Error("copy overwrote an existing file")
	}
	d.Close()
	for _, p := range []string{path, dst} {
		d, err := Open(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		all, err := d.MPZPs(ctx, "a", 10)
		if err != nil || len(all) != 2 || all[0].Zone != "MN2" {
			t.Fatal(all, err)
		}
		last, _ := d.MPZPs(ctx, "", 10)
		if len(last) != 1 || last[0].Zone != "MN2" {
			t.Error("newest per parcel", last)
		}
		an, err := d.Analyses(ctx, "a", 0, true, 10)
		if err != nil || len(an) != 1 || strings.Contains(an[0].Text, "00012345") {
			t.Error(an, err)
		}
		d.Close()
	}
}

func TestCopyRelativePath(t *testing.T) {
	t.Chdir(t.TempDir())
	ctx := context.Background()
	d, err := Open(ctx, "a.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := Copy(ctx, "a.db", "b.db"); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat("b.db"); err != nil || st.Size() == 0 {
		t.Fatal(st, err)
	}
}
