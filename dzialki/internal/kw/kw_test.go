package kw

import (
	"regexp"
	"strings"
	"testing"
)

// long is anything that could still be a register number.
var long = regexp.MustCompile(`\d{4}`)

// Numbers below are made up.
func TestRedact(t *testing.T) {
	for _, s := range []string{
		"KW WA1I/00000000/0", "wa5m / 00000001 / 2", "WA1I-00000000-0", "WA1I00000000/0", "KW nr 12345",
		"księga wieczysta nr 1234/56", "księgi wieczystej numer WA1P/00000000/1", "ks. wiecz. 99887", "Kw. nr: 45 678", "KW:12345",
		"zapis w księdze wieczystej nr 12345", "księdze wieczystej o numerze 12345", "KW-12345", "KW nr **12345**", "WA1I/12345/6",
		"WA1I\u00a0/\u00a000000000\u00a0/\u00a00", "WA1I\u201000000000\u20110", "WA1I\u221200000000\u22120", "WA1I_00000000_0", "_WA1I/00000000/0_",
		"**WA1I**/00000000/0", "WA1I%2F00000000%2F0", "WA1I|00000000|0", "ksie\u0328ga wieczysta 12345", "800 m KW 12345", "12/3 kw 12345",
		"https://x.pl/?kw=1&n=WA1I%2F00000000%2F0", "WA1I/00000000 12",
		"dane z ksiąg wieczystych nr 00012345/6", "numery ksiąg wieczystych: 12345, 67890", "KSIĄG WIECZYSTYCH 12345", "ksiag wieczystych 12345",
		"KW nr WA1I/00012345/6 i 00012346/7", "KW nr 12345, 67890; 23456 oraz nr 34567",
	} {
		out, n := Redact("Dojazd " + s + " koniec")
		if n == 0 || long.MatchString(out) || !strings.HasPrefix(out, "Dojazd ") || !strings.HasSuffix(out, " koniec") {
			t.Errorf("%q -> %q (%d)", s, out, n)
		}
	}
	for _, s := range []string{
		"działka 141804_4.0099.12/34 ma 1234 m kw. 120 m od drogi", "uchwała nr XII/123/2024 z 2024-01-05",
		"cena 685000 zł, 1200 m kw.", "https://example.org/a/12345678", "KW nieznana", "tel. 22 1234567",
		"ceny w III kw. 2026 wzrosły", "IV kw 2025: 350 zł/m2", "przyłącze 14 kW 400 V", "moc 15 kW 230/400 V", "moc 14 KW, 230 V", "1200 m. kw. 350 zł", "1200 metrów kw. 350 000 zł", "teren MN1U i 12 KDW, 141804_4.0016.12/3",
	} {
		if out, n := Redact(s); n != 0 {
			t.Errorf("%q changed to %q", s, out)
		}
	}
}

// A value after a removed number must survive when it is a price, an area or a date.
func TestRedactKeepsValues(t *testing.T) {
	for _, v := range []string{"685000 zł", "120 m od drogi", "12000 m2", "2024-01-05"} {
		if out, n := Redact("KW nr 12345, " + v); n != 1 || !strings.HasSuffix(out, ", "+v) {
			t.Errorf("%q -> %q (%d)", v, out, n)
		}
	}
}
