// Package wfs is a minimal WFS 2.0 client for the Geoportal MapServer services.
package wfs

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mjasion/balena-home/dzialki/internal/geo"
)

const (
	PageLimit   = 1000 // hard limit of both services
	maxBody     = 96 << 20
	maxAttempts = 7
)

type Client struct {
	HTTP    *http.Client
	Backoff time.Duration // first retry delay, doubled every time
	Log     func(format string, args ...any)
}

type Feature struct {
	ID    string
	Props map[string]string
	Geom  geo.Geom
}

type Query struct {
	URL, Layer, Filter, SortBy string
	Start, Count               int
}

// permanent marks an error that another attempt cannot fix.
type permanent struct{ error }

func (p permanent) Unwrap() error { return p.error }

func (c *Client) logf(f string, a ...any) {
	if c.Log != nil {
		c.Log(f, a...)
	}
}

// Retry runs f until it succeeds, fails permanently or runs out of attempts.
// Geoportal regularly drops connections, so every request goes through it.
func (c *Client) Retry(ctx context.Context, what string, f func() error) error {
	wait := c.Backoff
	for try := 1; ; try++ {
		err := f()
		var p permanent
		if err == nil || errors.As(err, &p) || try == maxAttempts || ctx.Err() != nil {
			if err != nil {
				return fmt.Errorf("%s: %w", what, err)
			}
			return nil
		}
		c.logf("%s: próba %d nieudana: %v", what, try, err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(wait*2, 30*time.Second)
	}
}

// StatusError classifies an HTTP status: 4xx other than 408/429 is final.
func StatusError(code int) error {
	if code == http.StatusOK {
		return nil
	}
	err := fmt.Errorf("HTTP %d", code)
	if code >= 400 && code < 500 && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests {
		return permanent{err}
	}
	return err
}

func (c *Client) get(ctx context.Context, q Query, hits bool) ([]byte, error) {
	v := url.Values{
		"SERVICE": {"WFS"}, "VERSION": {"2.0.0"}, "REQUEST": {"GetFeature"},
		"TYPENAMES": {q.Layer}, "SRSNAME": {"urn:ogc:def:crs:EPSG::2180"},
	}
	if q.Filter != "" {
		v.Set("FILTER", q.Filter)
	}
	if hits {
		v.Set("RESULTTYPE", "hits")
	} else {
		v.Set("COUNT", strconv.Itoa(q.Count))
		if q.SortBy != "" {
			v.Set("SORTBY", q.SortBy)
			v.Set("STARTINDEX", strconv.Itoa(q.Start))
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, q.URL+"?"+v.Encode(), nil)
	if err != nil {
		return nil, permanent{err}
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; wfs-import)")
	res, err := c.HTTP.Do(req)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err // the URL alone is over a kilobyte of filter XML
		}
		return nil, err
	}
	defer res.Body.Close()
	if err := StatusError(res.StatusCode); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err == nil && len(b) > maxBody {
		err = permanent{errors.New("odpowiedź większa niż limit")}
	}
	return b, err
}

// Hits returns how many objects the service says match the filter.
func (c *Client) Hits(ctx context.Context, q Query) (n int, err error) {
	err = c.Retry(ctx, "liczba "+q.Layer, func() error {
		b, err := c.get(ctx, q, true)
		if err != nil {
			return err
		}
		if _, n, err = Parse(b); err == nil && n < 0 {
			err = errors.New("usługa nie podała liczby obiektów")
		}
		return err
	})
	return n, err
}

// Page fetches and fully validates one page of objects.
func (c *Client) Page(ctx context.Context, q Query) (fs []Feature, err error) {
	if q.Count == 0 {
		q.Count = PageLimit
	}
	err = c.Retry(ctx, fmt.Sprintf("strona %s od %d", q.Layer, q.Start), func() error {
		b, err := c.get(ctx, q, false)
		if err != nil {
			return err
		}
		fs, _, err = Parse(b)
		return err
	})
	return fs, err
}

// Parse reads a whole FeatureCollection. It fails on a service exception, on a
// truncated document and when the number of objects differs from numberReturned.
// The service does not state the total for a full page and for an empty result:
// matched is then -1, and the caller has to compare its final count with Hits.
func Parse(b []byte) (fs []Feature, matched int, err error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	returned, closed, unknown := -1, false, false
	matched = -1
	for {
		t, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, fmt.Errorf("niepełna odpowiedź XML: %w", err)
		}
		if e, ok := t.(xml.EndElement); ok && e.Name.Local == "FeatureCollection" {
			closed = true
		}
		e, ok := t.(xml.StartElement)
		if !ok {
			continue
		}
		switch e.Name.Local {
		case "ExceptionReport", "ServiceExceptionReport", "html":
			return nil, 0, fmt.Errorf("usługa zwróciła błąd: %s", strings.Join(strings.Fields(plainText(b)), " "))
		case "FeatureCollection":
			for _, a := range e.Attr {
				v, convErr := strconv.Atoi(a.Value)
				switch a.Name.Local {
				case "numberMatched":
					if a.Value == "unknown" {
						matched, unknown = -1, true
						continue
					}
					if convErr != nil {
						return nil, 0, fmt.Errorf("numberMatched = %q", a.Value)
					}
					matched = v
				case "numberReturned":
					if convErr != nil {
						return nil, 0, fmt.Errorf("numberReturned = %q", a.Value)
					}
					returned = v
				}
			}
		case "member":
			f, err := member(d)
			if err != nil {
				return nil, 0, err
			}
			fs = append(fs, f)
		}
	}
	if !closed || returned < 0 {
		return nil, 0, errors.New("odpowiedź nie jest kompletnym FeatureCollection")
	}
	if matched < 0 && !unknown {
		return nil, 0, errors.New("odpowiedź nie podaje numberMatched")
	}
	if len(fs) != returned {
		return nil, 0, fmt.Errorf("usługa zapowiedziała %d obiektów, przyszło %d", returned, len(fs))
	}
	if unknown && returned > 0 && returned < PageLimit {
		return nil, 0, errors.New("usługa nie podała liczby obiektów dla niepełnej strony")
	}
	return fs, matched, nil
}

func plainText(b []byte) string {
	d := xml.NewDecoder(bytes.NewReader(b))
	var s strings.Builder
	for s.Len() < 400 {
		t, err := d.Token()
		if err != nil {
			break
		}
		if c, ok := t.(xml.CharData); ok {
			s.Write(c)
		}
	}
	return s.String()
}

func member(d *xml.Decoder) (Feature, error) {
	f := Feature{Props: map[string]string{}}
	depth, name, hole := 0, "", false
	var text strings.Builder
	for {
		t, err := d.Token()
		if err != nil {
			return f, fmt.Errorf("niepełna odpowiedź XML: %w", err)
		}
		switch t := t.(type) {
		case xml.StartElement:
			depth++
			text.Reset()
			switch {
			case depth == 1:
				for _, a := range t.Attr {
					if a.Name.Local == "id" {
						f.ID = a.Value
					}
				}
			case depth == 2:
				name = t.Name.Local
			case t.Name.Local == "exterior":
				hole = false
			case t.Name.Local == "interior":
				hole = true
			}
		case xml.CharData:
			text.Write(t)
		case xml.EndElement:
			if depth == 0 { // </wfs:member>
				return f, nil
			}
			depth--
			n := t.Name.Local
			switch {
			case name == "boundedBy":
			case n == "posList" || n == "pos":
				pts, err := points(text.String())
				if err != nil {
					return f, fmt.Errorf("%s: %w", f.ID, err)
				}
				f.Geom.Parts = append(f.Geom.Parts, geo.Part{Hole: hole, Pts: pts})
				hole = false
			case n == "LinearRing":
				f.Geom.Kind = geo.KindArea
			case n == "LineString" || n == "LineStringSegment":
				f.Geom.Kind = geo.KindLine
			case n == "Point":
				f.Geom.Kind = geo.KindPoint
			case n == "Arc" || n == "Circle" || n == "ArcString":
				return f, fmt.Errorf("%s: nieobsługiwana geometria %s", f.ID, n)
			case n == "timePosition" || depth == 1:
				if s := strings.TrimSpace(text.String()); s != "" {
					f.Props[name] = s
				}
			}
			text.Reset()
		}
	}
}

// points parses "northing easting" pairs, the axis order of EPSG:2180 in GML.
func points(s string) ([]geo.Point, error) {
	w := strings.Fields(s)
	if len(w) == 0 || len(w)%2 != 0 {
		return nil, errors.New("nieparzysta lista współrzędnych")
	}
	p := make([]geo.Point, len(w)/2)
	for i := range p {
		n, err1 := strconv.ParseFloat(w[2*i], 64)
		e, err2 := strconv.ParseFloat(w[2*i+1], 64)
		if err := errors.Join(err1, err2); err != nil {
			return nil, err
		}
		// Mazowsze: wrong axis order would put northing above 540 km.
		if n < 0 || n > 900000 || e < 0 || e > 900000 {
			return nil, fmt.Errorf("współrzędne poza EPSG:2180: %v %v", n, e)
		}
		p[i] = geo.Point{X: e, Y: n}
	}
	return p, nil
}

func filter(s string) string {
	return `<fes:Filter xmlns:fes="http://www.opengis.net/fes/2.0" xmlns:gml="http://www.opengis.net/gml/3.2">` + s + `</fes:Filter>`
}

func bbox(field string, b geo.Box) string {
	return fmt.Sprintf(`<fes:BBOX><fes:ValueReference>%s</fes:ValueReference><gml:Envelope srsName="urn:ogc:def:crs:EPSG::2180"><gml:lowerCorner>%.3f %.3f</gml:lowerCorner><gml:upperCorner>%.3f %.3f</gml:upperCorner></gml:Envelope></fes:BBOX>`,
		field, b.MinY, b.MinX, b.MaxY, b.MaxX)
}

func like(field, prefix string) string {
	return fmt.Sprintf(`<fes:PropertyIsLike wildCard="*" singleChar="." escapeChar="!"><fes:ValueReference>%s</fes:ValueReference><fes:Literal>%s*</fes:Literal></fes:PropertyIsLike>`, field, prefix)
}

func BoxFilter(field string, b geo.Box) string { return filter(bbox(field, b)) }

func PrefixFilter(field, prefix string) string { return filter(like(field, prefix)) }

func BoxPrefixFilter(geomField string, b geo.Box, field, prefix string) string {
	return filter("<fes:And>" + bbox(geomField, b) + like(field, prefix) + "</fes:And>")
}
