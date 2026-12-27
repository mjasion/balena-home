package wfs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const head = `<?xml version='1.0' encoding="UTF-8" ?><wfs:FeatureCollection xmlns:ms="m" xmlns:gml="http://www.opengis.net/gml/3.2" xmlns:wfs="http://www.opengis.net/wfs/2.0" numberMatched="7" numberReturned="1"><wfs:boundedBy><gml:Envelope><gml:lowerCorner>1 2</gml:lowerCorner></gml:Envelope></wfs:boundedBy>`
const one = `<wfs:member><ms:dzialki gml:id="dzialki.X"><gml:boundedBy><gml:Envelope><gml:lowerCorner>1 2</gml:lowerCorner></gml:Envelope></gml:boundedBy>
<ms:geom><gml:Polygon><gml:exterior><gml:LinearRing><gml:posList>470000 630000 470000 630010 470010 630010 470010 630000 470000 630000</gml:posList></gml:LinearRing></gml:exterior>
<gml:interior><gml:LinearRing><gml:posList>470001 630001 470001 630002 470002 630002 470001 630001</gml:posList></gml:LinearRing></gml:interior></gml:Polygon></ms:geom>
<ms:ID>14.1/2</ms:ID><ms:EMPTY></ms:EMPTY><ms:DOK gml:id="q"><gml:timePosition>2024-01-05</gml:timePosition></ms:DOK></ms:dzialki></wfs:member>`
const tail = `</wfs:FeatureCollection>`

func TestParse(t *testing.T) {
	fs, matched, err := Parse([]byte(head + one + tail))
	if err != nil || matched != 7 || len(fs) != 1 {
		t.Fatal(fs, matched, err)
	}
	f := fs[0]
	if f.ID != "dzialki.X" || f.Props["ID"] != "14.1/2" || f.Props["DOK"] != "2024-01-05" || len(f.Props) != 2 {
		t.Errorf("props %v", f)
	}
	if len(f.Geom.Parts) != 2 || !f.Geom.Parts[1].Hole || f.Geom.Area() != 99.5 || f.Geom.Box().MinX != 630000 {
		t.Errorf("geometry %+v", f.Geom)
	}
}

func TestParseUnknownTotal(t *testing.T) {
	h := strings.Replace(head, `Matched="7"`, `Matched="unknown"`, 1)
	if _, _, err := Parse([]byte(h + one + tail)); err == nil {
		t.Error("unknown total accepted for a partial page")
	}
	h = strings.Replace(h, `Returned="1"`, `Returned="1000"`, 1)
	fs, matched, err := Parse([]byte(h + strings.Repeat(one, PageLimit) + tail))
	if err != nil || matched != -1 || len(fs) != PageLimit {
		t.Error(len(fs), matched, err)
	}
	h = strings.Replace(h, `Returned="1000"`, `Returned="0"`, 1)
	if fs, matched, err := Parse([]byte(h + tail)); err != nil || matched != -1 || len(fs) != 0 {
		t.Error("empty tile:", len(fs), matched, err)
	}
}

func TestParseRejects(t *testing.T) {
	for name, doc := range map[string]string{
		"truncated":  head + one,
		"short page": head + tail,
		"extra":      head + one + one + tail,
		"exception":  `<ows:ExceptionReport xmlns:ows="o"><ows:Exception><ows:ExceptionText>zepsute</ows:ExceptionText></ows:Exception></ows:ExceptionReport>`,
		"empty":      ``,
	} {
		if _, _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestMissingTotal(t *testing.T) {
	bare := strings.Replace(head, ` numberMatched="7"`, "", 1)
	if bare == head {
		t.Fatal("the attribute is still there")
	}
	if _, _, err := Parse([]byte(bare + one + tail)); err == nil {
		t.Error("answer without numberMatched accepted")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.NewReplacer(`Matched="7"`, `Matched="unknown"`, `Returned="1"`, `Returned="0"`).Replace(head) + tail))
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), Backoff: time.Millisecond}
	if n, err := c.Hits(context.Background(), Query{URL: srv.URL, Layer: "x"}); err == nil {
		t.Errorf("unknown count accepted as %d", n)
	}
}

func TestRetry(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "bad"):
			calls.Add(1)
			w.WriteHeader(403)
		case calls.Add(1) == 1:
			panic(http.ErrAbortHandler)
		case calls.Load() == 2:
			w.Write([]byte(head + one)) // truncated
		default:
			w.Write([]byte(head + one + tail))
		}
	}))
	defer srv.Close()
	srv.Config.ErrorLog = nil
	c := &Client{HTTP: srv.Client(), Backoff: time.Millisecond}
	if fs, err := c.Page(context.Background(), Query{URL: srv.URL, Layer: "x"}); err != nil || len(fs) != 1 || calls.Load() != 3 {
		t.Fatal(fs, err, calls.Load())
	}
	calls.Store(0)
	if _, err := c.Page(context.Background(), Query{URL: srv.URL + "/bad", Layer: "x"}); err == nil || calls.Load() != 1 {
		t.Fatal("403 must not be retried", err, calls.Load())
	}
}
