package serwer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mjasion/balena-home/dzialki/internal/atrapa"
	"github.com/mjasion/balena-home/dzialki/internal/mapy"
	"github.com/mjasion/balena-home/dzialki/internal/wfs"
)

type client struct {
	t *testing.T
	s *mcp.ClientSession
}

func start(t *testing.T, dir string) (client, *httptest.Server) {
	t.Helper()
	srv, err := New(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(srv.Handler())
	s, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).
		Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: h.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(); h.Close(); srv.Close() })
	return client{t, s}, h
}

// call returns the text of the answer and whether the tool reported an error.
func (c client) call(tool string, args map[string]any) (string, bool) {
	c.t.Helper()
	r, err := c.s.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return err.Error(), true
	}
	var b strings.Builder
	for _, x := range r.Content {
		b.WriteString(x.(*mcp.TextContent).Text)
	}
	return b.String(), r.IsError
}

func (c client) ok(tool string, args map[string]any) (m map[string]any) {
	c.t.Helper()
	text, failed := c.call(tool, args)
	if failed {
		c.t.Fatalf("%s %v: %s", tool, args, text)
	}
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		c.t.Fatalf("%s: %v in %s", tool, err, text)
	}
	return m
}

func load(t *testing.T, f *atrapa.Fake, dir string) {
	t.Helper()
	c := mapy.DefaultConfig()
	c.Dir, c.EGIB, c.RCN, c.BDOT = dir, f.URL+"/egib", f.URL+"/rcn", f.URL+"/bdot/%s.zip"
	c.Counties, c.Log = []string{atrapa.County}, func(string, ...any) {}
	c.Client = &wfs.Client{HTTP: http.DefaultClient, Backoff: time.Microsecond, Log: c.Log}
	if err := mapy.Import(context.Background(), c); err != nil {
		t.Fatal(err)
	}
}

func TestTools(t *testing.T) {
	t.Parallel()
	c, _ := start(t, t.TempDir())
	r, err := c.s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	args := map[string][]string{}
	for _, tool := range r.Tools {
		b, _ := json.Marshal(tool.InputSchema)
		var s struct{ Properties map[string]any }
		json.Unmarshal(b, &s)
		for k := range s.Properties {
			args[tool.Name] = append(args[tool.Name], k)
		}
		if ro := strings.HasSuffix(tool.Name, "zapisz"); tool.Annotations == nil || tool.Annotations.ReadOnlyHint == ro {
			t.Errorf("%s: wrong read-only hint", tool.Name)
		}
	}
	if len(args) != 6 {
		t.Errorf("tools: %v", args)
	}
	for tool, want := range map[string][]string{
		"dzialka_raport": {"id", "lata_cen", "promien_cen_m"}, "mpzp_odczytaj": {"id", "limit"}, "analiza_odczytaj": {"id", "limit", "wersja"},
	} {
		if slices.Sort(args[tool]); !slices.Equal(args[tool], want) {
			t.Errorf("%s takes %v, want %v", tool, args[tool], want)
		}
	}
}

func TestWithoutMap(t *testing.T) {
	t.Parallel()
	c, h := start(t, t.TempDir())
	if text, failed := c.call("dzialka_raport", map[string]any{"id": atrapa.Main}); !failed || !strings.Contains(text, "dzialki import") {
		t.Errorf("report without a map: %v %s", failed, text)
	}
	c.ok("mpzp_zapisz", map[string]any{"id": atrapa.Main, "status": "brak_planu", "link": "https://example.org/", "data_sprawdzenia": "2026-12-01"})
	r, err := http.Get(h.URL + "/health")
	if err != nil || r.StatusCode != 200 {
		t.Errorf("health without a map: %v %v", r, err)
	}
}

func TestNotes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	c, _ := start(t, dir)
	c.ok("mpzp_zapisz", map[string]any{"id": atrapa.Main, "status": "plan", "uchwala": "XX/1/2020", "strefa": "MN1", "wysokosc": "9 m",
		"uwagi": "działka 1234 m kw., KW WA5M/00012345/6", "link": "https://example.org/plan.pdf", "data_sprawdzenia": "2026-12-01"})
	c.ok("analiza_zapisz", map[string]any{"id": atrapa.Main, "tytul": "Pierwsza", "tresc": "księga WA1P/00054321/0 bez obciążeń"})
	c.ok("analiza_zapisz", map[string]any{"id": atrapa.Main, "tytul": "Druga", "tresc": "ok", "ocena": "warto"})

	text, _ := c.call("mpzp_odczytaj", map[string]any{"id": atrapa.Main})
	for _, want := range []string{"XX/1/2020", "MN1", "1234 m kw.", "[usunięto numer KW]", "2026-12-01"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in %s", want, text)
		}
	}
	if got := c.ok("analiza_odczytaj", map[string]any{"id": atrapa.Main}); len(got["pozycje"].([]any)) != 2 {
		t.Errorf("analyses: %v", got)
	}
	if got := c.ok("analiza_odczytaj", map[string]any{"id": atrapa.Main, "limit": 1}); len(got["pozycje"].([]any)) != 1 {
		t.Errorf("limit ignored: %v", got)
	}
	if text, _ := c.call("mpzp_odczytaj", map[string]any{"id": "141804_4.0016.7"}); !strings.Contains(text, "uwaga") {
		t.Errorf("no explanation for an empty answer: %s", text)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "ustalenia.db*"))
	for _, f := range files {
		if b, _ := os.ReadFile(f); strings.Contains(string(b), "00012345") || strings.Contains(string(b), "00054321") {
			t.Errorf("%s holds a land register number", f)
		}
	}
}

func TestRejects(t *testing.T) {
	t.Parallel()
	c, _ := start(t, t.TempDir())
	plan := func(k string, v any) map[string]any {
		m := map[string]any{"id": atrapa.Main, "status": "plan", "uchwala": "U", "strefa": "S", "link": "https://example.org/", "data_sprawdzenia": "2026-12-01"}
		m[k] = v
		return m
	}
	for _, x := range []struct {
		tool string
		args map[string]any
	}{
		{"dzialka_znajdz", map[string]any{}},
		{"dzialka_znajdz", map[string]any{"lat": 52.1}},
		{"dzialka_znajdz", map[string]any{"numer": "1", "powierzchnia_m2": -1}},
		{"dzialka_raport", map[string]any{"id": "12/3"}},
		{"mpzp_zapisz", plan("id", "12/3")},
		{"mpzp_zapisz", plan("id", "141804_4.0016.WA1I/00000000/0")},
		{"mpzp_zapisz", plan("status", "może")},
		{"mpzp_zapisz", plan("strefa", "")},
		{"mpzp_zapisz", plan("data_sprawdzenia", "2999-01-01")},
		{"mpzp_zapisz", plan("link", "")},
		{"mpzp_zapisz", plan("link", "javascript:alert(1)")},
		{"mpzp_zapisz", plan("link", "https://user:pass@example.org/")},
		{"mpzp_zapisz", plan("uwagi", strings.Repeat("x", 4001))},
		{"mpzp_zapisz", plan("nieznane", "x")},
		{"analiza_zapisz", map[string]any{"id": atrapa.Main, "tytul": "x"}},
	} {
		if text, failed := c.call(x.tool, x.args); !failed {
			t.Errorf("%s %.80v accepted: %s", x.tool, x.args, text)
		}
	}
	if got := c.ok("mpzp_odczytaj", map[string]any{"id": atrapa.Main}); len(got["pozycje"].([]any)) != 0 {
		t.Errorf("a rejected note was saved: %v", got)
	}
	c.ok("mpzp_zapisz", plan("uwagi", "x")) // the base of the cases above is valid
}

func TestMapTools(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := atrapa.New(t)
	c, h := start(t, dir) // started before the first import, as on a new device
	load(t, f, dir)

	if got := c.ok("dzialka_znajdz", map[string]any{"obreb": "Łąki", "powierzchnia_m2": 4000, "tolerancja_proc": 1}); got["znaleziono"].(float64) != 3 {
		t.Errorf("find: %v", got)
	} else if len(got["zrodla"].([]any)) == 0 {
		t.Error("find gives no sources")
	}
	c.ok("mpzp_zapisz", map[string]any{"id": atrapa.Main, "status": "plan", "uchwala": "XX/1/2020", "strefa": "MN1",
		"link": "https://example.org/", "data_sprawdzenia": "2026-12-01"})
	text, failed := c.call("dzialka_raport", map[string]any{"id": atrapa.Main})
	if failed {
		t.Fatal(text)
	}
	for _, want := range []string{"XX/1/2020", "zrodla", "2026-03-10", "2026-11-05", "wykazuje 2 wpisów, a udostępnia 1", "brak w bazie"} {
		if !strings.Contains(text, want) {
			t.Errorf("report has no %q", want)
		}
	}
	if strings.Contains(text, "Tajny") {
		t.Error("report names a seller or a buyer")
	}
	if text, failed := c.call("dzialka_raport", map[string]any{"id": "141804_4.0016.404"}); !failed || !strings.Contains(text, "1418") {
		t.Errorf("unknown parcel: %v %s", failed, text)
	}

	// A new import is picked up without a restart, a broken file is not.
	f.Edit("egib/dzialki", func(o []atrapa.Object) []atrapa.Object {
		p := map[string]string{}
		for k, v := range o[0].Props {
			p[k] = v
		}
		p["KLASOUZYTKI_EGIB"] = "NOWA"
		o[0].Props = p
		return o
	})
	load(t, f, dir)
	if text, _ := c.call("dzialka_raport", map[string]any{"id": atrapa.Main}); !strings.Contains(text, "NOWA") {
		t.Error("the new file is not used")
	}
	bad := filepath.Join(dir, "bad")
	os.WriteFile(bad, []byte("not a database"), 0o600)
	os.Rename(bad, filepath.Join(dir, mapy.FileName))
	if text, _ := c.call("dzialka_raport", map[string]any{"id": atrapa.Main}); !strings.Contains(text, "NOWA") {
		t.Errorf("a broken file replaced a good one: %s", text)
	}
	if r, err := http.Get(h.URL + "/health"); err != nil || r.StatusCode != 200 {
		t.Errorf("health: %v %v", r, err)
	}
}

func TestHTTP(t *testing.T) {
	t.Parallel()
	_, h := start(t, t.TempDir())
	const body = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	do := func(method, path, body, origin string) int {
		r, _ := http.NewRequest(method, h.URL+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := do("POST", "/mcp", body, ""); got != 200 {
		t.Errorf("plain request: %d", got)
	}
	if got := do("POST", "/mcp", body, "https://evil.example"); got != 403 {
		t.Errorf("foreign origin: %d", got)
	}
	if got := do("POST", "/mcp", `{"x":"`+strings.Repeat("x", 2<<20)+`"}`, ""); got < 400 {
		t.Errorf("2 MB body: %d", got)
	}
	if got := do("GET", "/", "", ""); got != 404 {
		t.Errorf("other path: %d", got)
	}
}
