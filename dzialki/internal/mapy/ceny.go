package mapy

import (
	"context"
	"database/sql"
	"math"
	"regexp"
	"strings"
)

// Values of ceny.udzial: was the whole property sold, or only a share in it?
const (
	shareWhole   = "całość"
	sharePart    = "udział"
	shareUnknown = "nieznany"
)

// Notes that accompany a price per m² instead of explaining why there is none.
const (
	noteShare = "udział nieznany w rejestrze: cena może dotyczyć udziału, a nie całości"
	noteDeal  = "cena całej transakcji, a rejestr nie wydaje wszystkich wpisów: transakcja mogła obejmować więcej nieruchomości"
)

// Descriptions of flats routinely mention the share in the common parts of the
// building that comes with the flat. That does not make it a sale of a share.
var commonShare = regexp.MustCompile(`(?i)udzia\p{L}*[^.;]{0,60}?(?:nieruchomo\p{L}*\s+wsp[óo]ln|cz[ęe][śs]ci\p{L}*\s+wsp[óo]ln)\p{L}*|` +
	`w[łl]asno[śs]ci[ąa]\s+(?:tego\s+)?lokalu[^.;]{0,60}?zwi[ąa]zan[^.;]{0,20}?udzia\p{L}*`)

// saleShare reads the share from its own field and, when that is empty ("/"),
// from the free-text description, which itself is not stored.
func saleShare(layer, share, text string) string {
	share = strings.ReplaceAll(share, " ", "")
	if n, d, ok := strings.Cut(share, "/"); ok && n != "" && d != "" {
		if n == d {
			return shareWhole
		}
		return sharePart
	}
	if strings.Contains(strings.ToLower(commonShare.ReplaceAllString(text, "")), "udzia") {
		return sharePart
	}
	if layer == "lokale" && commonShare.MatchString(text) {
		return shareWhole
	}
	return shareUnknown
}

type priceRow struct {
	nr                                           int64
	layer, county, tran, nier, share, whole, obj string
	tranPrice, nierArea, nierPrice               sql.NullFloat64
	area, price, egib                            sql.NullFloat64
}

// Units of land area differ between counties (m² or hectares) and are not
// declared anywhere, so they are recognised by comparison with EGiB.
func unit(area, egib sql.NullFloat64) float64 {
	if !area.Valid || !egib.Valid || area.Float64 <= 0 || egib.Float64 <= 0 {
		return 0
	}
	switch r := egib.Float64 / area.Float64; {
	case math.Abs(r-1) < 0.02:
		return 1
	case math.Abs(r/10000-1) < 0.02:
		return 10000
	}
	return 0
}

// derivePrices fills pow_m2 and cena_m2 where they follow from the data without
// guessing, and otherwise says in uwaga why there is no price per m². Counties in
// partial have records that the service counts but never hands out.
func derivePrices(ctx context.Context, tx *sql.Tx, partial map[string]bool) error {
	if _, err := tx.ExecContext(ctx, "CREATE INDEX temp_dz ON dzialki(id); CREATE INDEX temp_tran ON ceny(transakcja, nr)"); err != nil {
		return err
	}
	units, err := areaUnits(ctx, tx)
	if err != nil {
		return err
	}
	up, err := tx.PrepareContext(ctx, "UPDATE ceny SET pow_m2=?, cena_m2=?, uwaga=? WHERE nr=?")
	if err != nil {
		return err
	}
	defer up.Close()
	// Deals are read in batches: all prices at once would not fit in the Pi's memory limit.
	const batch = 5000
	var pending []priceRow
	for last, lastNr := "", int64(-1); ; {
		rows, err := tx.QueryContext(ctx, `SELECT nr,warstwa,powiat,transakcja,nier_rodzaj,nier_udzial,udzial,obiekt,cena_trans,nier_pow,nier_cena,pow,cena,
			(SELECT pow_ewid FROM dzialki d WHERE d.id=ceny.obiekt LIMIT 1) FROM ceny WHERE (transakcja,nr)>(?,?) ORDER BY transakcja,nr LIMIT ?`, last, lastNr, batch)
		if err != nil {
			return err
		}
		n := 0
		for rows.Next() {
			var r priceRow
			if err := rows.Scan(&r.nr, &r.layer, &r.county, &r.tran, &r.nier, &r.share, &r.whole, &r.obj, &r.tranPrice, &r.nierArea, &r.nierPrice, &r.area, &r.price, &r.egib); err != nil {
				rows.Close()
				return err
			}
			pending = append(pending, r)
			last, lastNr = r.tran, r.nr
			n++
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		for len(pending) > 0 {
			end := 1
			for end < len(pending) && pending[end].tran == pending[0].tran {
				end++
			}
			if end == len(pending) && n == batch {
				break // the deal may continue in the next batch
			}
			if err := deal(ctx, up, pending[:end], units, partial); err != nil {
				return err
			}
			pending = pending[end:]
		}
		if n < batch {
			break
		}
		pending = append([]priceRow(nil), pending...)
	}
	_, err = tx.ExecContext(ctx, "DROP INDEX temp_dz; DROP INDEX temp_tran")
	return err
}

// areaUnits finds the unit used by at least 95 % of comparable records of a county.
func areaUnits(ctx context.Context, tx *sql.Tx) (map[string]float64, error) {
	rows, err := tx.QueryContext(ctx, "SELECT powiat,pow,(SELECT pow_ewid FROM dzialki d WHERE d.id=ceny.obiekt LIMIT 1) FROM ceny WHERE warstwa='dzialki'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	votes := map[string]map[float64]int{}
	for rows.Next() {
		var c string
		var area, egib sql.NullFloat64
		if err := rows.Scan(&c, &area, &egib); err != nil {
			return nil, err
		}
		if u := unit(area, egib); u > 0 {
			if votes[c] == nil {
				votes[c] = map[float64]int{}
			}
			votes[c][u]++
		}
	}
	units := map[string]float64{}
	for c, v := range votes {
		for u, n := range v {
			if n*100 >= 95*(v[1]+v[10000]) {
				units[c] = u
			}
		}
	}
	return units, rows.Err()
}

// deal derives the prices of all records of one transaction.
func deal(ctx context.Context, up *sql.Stmt, all []priceRow, units map[string]float64, partial map[string]bool) error {
	type property struct {
		kind, share string
		area, price sql.NullFloat64
	}
	props := map[property]bool{}
	parcels := map[string]float64{} // distinct parcels with area in m², -1 when unknown
	homes := 0
	m2 := make([]float64, len(all)) // land area in m², 0 when unknown
	for i, r := range all {
		props[property{r.nier, r.share, r.nierArea, r.nierPrice}] = true
		if r.layer != "dzialki" {
			homes++
			continue
		}
		u := unit(r.area, r.egib)
		if u == 0 {
			u = units[r.county]
		}
		if r.area.Valid && r.area.Float64 > 0 {
			m2[i] = r.area.Float64 * u
		}
		if m2[i] > 0 {
			parcels[r.obj] = m2[i]
		} else {
			parcels[r.obj] = -1
		}
	}
	for i, r := range all {
		// Some amounts have a misplaced decimal point: a part cannot cost more than the
		// whole. The margin leaves room for net and gross amounts.
		if r.tranPrice.Float64 > 0 && r.nierPrice.Float64 > 1.25*r.tranPrice.Float64 {
			r.nierPrice = r.tranPrice
		}
		for _, limit := range []float64{r.nierPrice.Float64, r.tranPrice.Float64} {
			if limit > 0 && r.price.Float64 > 1.25*limit {
				r.price = sql.NullFloat64{}
			}
		}
		var area, per any
		note, caution := "", ""
		fail := func(s string) {
			if note == "" {
				note = s
			}
		}
		if r.layer != "dzialki" { // usable floor area is always in m²
			if r.area.Valid && r.area.Float64 > 0 {
				area = r.area.Float64
			} else {
				fail("brak powierzchni")
			}
			if r.whole == sharePart {
				fail("cena za udział")
			}
			switch {
			case note != "":
			case r.price.Valid && r.price.Float64 > 0:
				per = r.price.Float64 / r.area.Float64
			case r.layer == "lokale" && len(props) == 1 && homes == 1 && r.tranPrice.Float64 > 0:
				per = r.tranPrice.Float64 / r.area.Float64
				if partial[r.county] {
					caution = noteDeal
				}
			default:
				fail("cena dotyczy całej transakcji, nie samego obiektu")
			}
			// A parking space is registered with the area of the whole hall.
			if v, ok := per.(float64); ok && r.layer == "lokale" && v < 500 {
				per = nil
				fail("cena zapewne za miejsce w hali, a powierzchnia dotyczy całej hali")
			}
		} else {
			if m2[i] > 0 {
				area = m2[i]
			} else {
				fail("nieznana powierzchnia lub jej jednostka")
			}
			if r.whole == sharePart {
				fail("cena za udział")
			}
			sum := 0.0
			for _, a := range parcels {
				if a < 0 {
					fail("nieznana powierzchnia innej działki z transakcji")
				}
				sum += a
			}
			land := r.nierArea.Float64 * units[r.county]
			total := r.nierPrice
			if !total.Valid || total.Float64 <= 0 {
				total = r.tranPrice
				if partial[r.county] {
					caution = noteDeal
				}
			}
			switch {
			case note != "":
			case r.price.Valid && r.price.Float64 > 0:
				per, caution = r.price.Float64/m2[i], ""
			case len(props) > 1:
				fail("transakcja obejmuje kilka nieruchomości")
			case land <= 0:
				fail("brak powierzchni nieruchomości")
			case math.Abs(sum/land-1) > 0.02:
				fail("powierzchnie działek nie sumują się do nieruchomości")
			case !total.Valid || total.Float64 <= 0:
				fail("brak ceny")
			default:
				per = total.Float64 / land
			}
		}
		if v, ok := per.(float64); ok {
			per, note = math.Round(v*100)/100, caution
			if r.whole == shareUnknown {
				note = noteShare
			}
		}
		if _, err := up.ExecContext(ctx, area, per, note, r.nr); err != nil {
			return err
		}
	}
	return nil
}
