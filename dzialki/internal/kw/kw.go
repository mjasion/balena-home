// Package kw removes land and mortgage register (księga wieczysta) numbers from
// text. The service must never store them, wherever the text came from.
package kw

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const Mask = "[usunięto numer KW]"

const (
	gap   = `(?:[\s\p{Z}/\\|_*.:,\-\x{2010}-\x{2015}\x{2212}]|%2F|%20)*`
	slash = `[\s\p{Z}*]*(?:[/\\|_\-\x{2010}-\x{2015}\x{2212}]|%2F)[\s\p{Z}*]*`
	court = `[A-Z]{2}\d[A-Z0-9]`
	end   = `(?:[^\p{L}\p{N}]|$)`
)

// In every pattern group 1 is the text to remove. The boundary in front is
// checked in code, because RE2 has no lookbehind and \b takes "_" for a letter.
var (
	// WA1I/00012345/6 with any separators or none, also without the check digit.
	electronic = regexp.MustCompile(`(?i)(` + court + gap + `\d{8}(?:` + gap + `\d)?)` + end)
	// WA1I/12345/6: leading zeros left out, so both separators are required.
	short = regexp.MustCompile(`(?i)([A-Z]{2}\d[A-Z]` + slash + `\d{1,8}` + slash + `\d)` + end)
	// "KW nr 12345", "księdze wieczystej o numerze 1234/56". Group 2 is a bare "kw",
	// 3 the word "number", 4 a court code, 5 the digits.
	named = regexp.MustCompile(`(?i)((?:(kw)|ksi(?:ę|ą|[ea]\x{328}?)(?:g|dz)\p{L}*[\s\p{Z}]+wieczyst\p{L}*|ks\.?[\s\p{Z}]*wiecz(?:yst\p{L}*|\.)?)` + gap +
		`((?:o[\s\p{Z}]+)?(?:nr|numer\p{L}*|no)` + gap + `)?(` + court + gap + `)?(\d(?:[ \x{a0}]?\d){2,}(?:` + slash + `\d+)?))`)

	// Further numbers of a list whose first number is already masked: "[...] i 00012346/7".
	next = regexp.MustCompile(`(?i)` + regexp.QuoteMeta(Mask) + `[\s\p{Z}*]*(?:[,;+&]|(?:i|oraz|lub)[\s\p{Z}])[\s\p{Z}*]*(?:(?:i|oraz|lub)[\s\p{Z}]+)?(?:(?:nr|numer\p{L}*)` + gap + `)?` +
		`(\d{3,8}` + slash + `\d|\d{5,8})` + end)
	measured = regexp.MustCompile(`(?i)^[\s\p{Z}]*(?:zł|pln|m|m2|m²|ha)(?:[^\p{L}\p{N}]|$)`)

	squareMetres = regexp.MustCompile(`(?i)(?:^|[^\p{L}])(?:[mk]?m\.?|metr\p{L}*)[\s\p{Z}]*$`)
	volts        = regexp.MustCompile(`^[\s\p{Z}]*k?V(?:[^\p{L}\p{N}]|$)`)
	quarter      = regexp.MustCompile(`(?:^|[^\p{L}\p{N}])(?:I{1,3}|IV|[1-4])\.?[\s\p{Z}]*$`)
	amount       = regexp.MustCompile(`\d[\s\p{Z}]*$`)
	year         = regexp.MustCompile(`^(?:19|20)\d\d(?:\D|$)`)
	unit         = regexp.MustCompile(`^[\s\p{Z}]*(?:V|A|W|kV|m)(?:[^\p{L}\p{N}]|$)`)
)

// Redact replaces register numbers and reports how many it removed.
func Redact(s string) (string, int) {
	n := 0
	for _, p := range []*regexp.Regexp{electronic, short, named} {
		var b strings.Builder
		last := 0
		for pos := 0; pos < len(s); {
			m := p.FindStringSubmatchIndex(s[pos:])
			if m == nil {
				break
			}
			for i := range m {
				if m[i] >= 0 {
					m[i] += pos
				}
			}
			if !starts(s[:m[2]]) || p == named && otherMeaning(s, m) {
				_, w := utf8.DecodeRuneInString(s[m[2]:])
				pos = m[2] + w
				continue
			}
			b.WriteString(s[last:m[2]])
			b.WriteString(Mask)
			last, pos = m[3], m[3]
			n++
		}
		b.WriteString(s[last:])
		s = b.String()
	}
	for pos := 0; ; {
		m := next.FindStringSubmatchIndex(s[pos:])
		if m == nil {
			return s, n
		}
		from, to := pos+m[2], pos+m[3]
		if measured.MatchString(s[to:]) { // a price or an area, not a number of the list
			pos = from
			continue
		}
		s = s[:from] + Mask + s[to:]
		pos = from
		n++
	}
}

// starts says whether a new word can begin after the given text.
func starts(before string) bool {
	if l := len(before); l >= 3 && (strings.EqualFold(before[l-3:], "%2F") || before[l-3:] == "%20") {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(before)
	return before == "" || !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

// otherMeaning recognises a bare "kw" that means square metres, a quarter of a
// year or kilowatts. In doubt it answers no, so that the number is removed.
func otherMeaning(s string, m []int) bool {
	if m[4] < 0 || m[6] >= 0 || m[8] >= 0 {
		return false
	}
	before, word, digits, after := s[:m[2]], s[m[4]:m[5]], s[m[10]:m[11]], s[m[11]:]
	switch {
	case word == "KW":
		return amount.MatchString(before) && volts.MatchString(after)
	case squareMetres.MatchString(before):
		return true
	case quarter.MatchString(before) && year.MatchString(digits):
		return true
	}
	return amount.MatchString(before) && (word == "kW" || unit.MatchString(after))
}
