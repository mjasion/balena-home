// dzialki is an MCP server with parcel data for three counties near Warsaw.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/mjasion/balena-home/dzialki/internal/mapy"
	"github.com/mjasion/balena-home/dzialki/internal/serwer"
	"github.com/mjasion/balena-home/dzialki/internal/ustalenia"
	"github.com/mjasion/balena-home/dzialki/internal/wfs"
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		log.Fatal("błąd: ", err)
	}
}

func dataDir() string {
	if d := os.Getenv("DATA_DIR"); d != "" {
		return d
	}
	return "/data"
}

func run(ctx context.Context, args []string) error {
	cmd := "serve"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "-h", "--help", "help":
		fmt.Println("dzialki [serve | import [-force] [-rownolegle N] | kopia [plik|-] | zdrowie]; dane w DATA_DIR (domyślnie /data)")
		return nil
	case "import":
		f := flag.NewFlagSet("import", flag.ExitOnError)
		c := mapy.DefaultConfig()
		f.BoolVar(&c.Force, "force", false, "przyjmij dane, nawet jeśli jest ich dużo mniej niż poprzednio")
		f.IntVar(&c.Workers, "rownolegle", c.Workers, "liczba równoległych zapytań")
		f.Parse(args)
		debug.SetMemoryLimit(256 << 20) // the container shares 512 MB with the server
		c.Dir, c.Log = dataDir(), log.Printf
		c.Client = &wfs.Client{HTTP: &http.Client{}, Backoff: time.Second, Log: log.Printf}
		return mapy.Import(ctx, c)
	case "serve":
		return serve(ctx)
	case "kopia":
		if len(args) > 0 && args[0] == "-" {
			return copyTo(ctx, os.Stdout)
		}
		dst := filepath.Join(dataDir(), "kopie", "ustalenia-"+time.Now().UTC().Format("20060102-150405")+".db")
		if len(args) > 0 {
			dst = args[0]
		} else if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		if err := ustalenia.Copy(ctx, filepath.Join(dataDir(), ustalenia.FileName), dst); err != nil {
			return err
		}
		fmt.Println(dst)
		if len(args) == 0 {
			fmt.Fprintln(os.Stderr, "Uwaga: ta kopia leży na tym samym dysku co oryginał. „kopia -” wypisuje ją na wyjście, żeby zapisać ją gdzie indziej.")
		}
		return nil
	case "zdrowie":
		c := http.Client{Timeout: 4 * time.Second}
		res, err := c.Get("http://127.0.0.1:8000/health")
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("HTTP %d", res.StatusCode)
		}
		return nil
	}
	return fmt.Errorf("nieznane polecenie %q (serve, import, kopia, zdrowie)", cmd)
}

func serve(ctx context.Context) error {
	debug.SetMemoryLimit(192 << 20)
	s, err := serwer.New(ctx, dataDir())
	if err != nil {
		return err
	}
	defer s.Close()
	h := &http.Server{Addr: ":8000", Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 90 * time.Second, IdleTimeout: 2 * time.Minute}
	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		done <- h.Shutdown(c)
	}()
	log.Print("serwer MCP na ", h.Addr)
	if err := h.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return <-done
}

// copyTo streams a snapshot of the findings, so it can be saved on another machine.
func copyTo(ctx context.Context, w io.Writer) error {
	dir, err := os.MkdirTemp(dataDir(), "kopia-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	tmp := filepath.Join(dir, ustalenia.FileName)
	if err := ustalenia.Copy(ctx, filepath.Join(dataDir(), ustalenia.FileName), tmp); err != nil {
		return err
	}
	f, err := os.Open(tmp)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}
