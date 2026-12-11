package mist

import (
	"bytes"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// defaultDateFormat is liquidjs's dateFormat option default.
const defaultDateFormat = "%A, %B %-e, %Y at %-l:%M %P %z"

const maxMs = 8.64e15 // JavaScript's Date range

var zones sync.Map // name → *time.Location

var (
	dayNames   = [...]string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}
	monthNames = [...]string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}
)

// dateFilter mirrors liquidjs's date filter running with TZ=UTC and the en-US locale.
func (r *renderer) dateFilter(v val, args []val, at int) val {
	if isNil(v) {
		return v
	}
	ms, ok := r.dateInput(v, at)
	if !ok {
		return v // liquidjs returns what it can't parse unchanged
	}
	format := defaultDateFormat
	if len(args) > 0 && !isNil(args[0]) {
		format = toStr(args[0], at)
	}
	z := zone{}
	if len(args) > 1 && !isNil(args[1]) {
		z = r.tzArg(args[1], ms, at)
	}
	var buf [64]byte
	out := strftime(buf[:0], ms, z, format, r.limits.Memory-r.spent, at)
	r.charge(len(out), at)
	return val{s: string(out), lit: litStr}
}

// dateInput returns v as epoch milliseconds, or false where liquidjs's parseDate fails.
// clock is Engine.Now, or time.Now when that's nil.
func (r *renderer) clock() func() time.Time {
	if r.now != nil {
		return r.now
	}
	return time.Now
}

func (r *renderer) dateInput(v val, at int) (int64, bool) {
	s, isStr := v.str()
	switch {
	case !isStr:
		f, ok := v.check(at).num(at)
		if !ok {
			bail(at, "date-input-type", "date of %T", v.any())
		}
		return clipMs(f * 1000)
	case s == "now" || s == "today":
		return r.clock()().UnixMilli(), true
	case s == "":
		return 0, false
	case strings.Trim(s, "0123456789") == "":
		f, _ := strconv.ParseFloat(s, 64)
		return clipMs(f * 1000)
	}
	if t, ok := isoMs(s); ok {
		return t, true
	}
	if t, ok := legacyMs(s); ok {
		return t, true
	}
	// ponytail: V8's fallback parser accepts still more (two-digit years, day rollover, any
	// month prefix); widen this if real inputs need it.
	bail(at, "date-string-format", "date of a string in none of the supported formats")
	return 0, false
}

// isoMs parses YYYY-MM-DD[(T| )HH:MM[:SS[.fraction]][Z|±HH:MM]] with in-range fields.
// V8 rolls over or rejects out-of-range fields; neither is worth mirroring.
func isoMs(s string) (int64, bool) {
	if len(s) < 10 || s[4] != '-' || s[7] != '-' {
		return 0, false
	}
	y, ok1 := digits(s[:4])
	mo, ok2 := digits(s[5:7])
	d, ok3 := digits(s[8:10])
	var h, mi, sec, ms, off int
	ok4, ok5, ok6 := true, true, true
	rest := s[10:]
	if rest != "" {
		if len(rest) < 6 || (rest[0] != 'T' && rest[0] != ' ') || rest[3] != ':' {
			return 0, false
		}
		h, ok4 = digits(rest[1:3])
		mi, ok5 = digits(rest[4:6])
		rest = rest[6:]
		if len(rest) >= 3 && rest[0] == ':' {
			sec, ok6 = digits(rest[1:3])
			rest = rest[3:]
			if rest != "" && rest[0] == '.' {
				n := 1
				for n < len(rest) && rest[n] >= '0' && rest[n] <= '9' {
					n++
				}
				if n == 1 || n > 10 {
					return 0, false
				}
				ms, _ = digits((rest[1:n] + "00")[:3]) // V8 truncates to milliseconds
				rest = rest[n:]
			}
		}
		switch {
		case rest == "" || rest == "Z":
		case len(rest) == 6 && (rest[0] == '+' || rest[0] == '-') && rest[3] == ':',
			len(rest) == 5 && (rest[0] == '+' || rest[0] == '-'):
			oh, ok7 := digits(rest[1:3])
			om, ok8 := digits(rest[len(rest)-2:])
			if !ok7 || !ok8 || oh > 23 || om > 59 {
				return 0, false
			}
			off = oh*60 + om
			if rest[0] == '-' {
				off = -off
			}
		default:
			return 0, false
		}
	}
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 || mo < 1 || mo > 12 || d < 1 ||
		d > time.Date(y, time.Month(mo)+1, 0, 0, 0, 0, 0, time.UTC).Day() || h > 23 || mi > 59 || sec > 59 {
		return 0, false
	}
	return time.Date(y, time.Month(mo), d, h, mi, sec, ms*1e6, time.UTC).UnixMilli() - int64(off)*60000, true
}

// digits parses a non-empty run of ASCII digits.
func digits(s string) (int, bool) {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		n = n*10 + int(s[i]-'0')
	}
	return n, s != ""
}

// clipMs is JavaScript's TimeClip: false for an invalid date.
func clipMs(f float64) (int64, bool) {
	if math.IsNaN(f) || math.Abs(f) > maxMs {
		return 0, false
	}
	return int64(f), true
}

// zone is the date filter's timezone argument: an offset east of UTC in minutes,
// and the name %Z prints. fixed is false without an argument.
type zone struct {
	east  int
	name  string
	fixed bool
}

func (r *renderer) tzArg(v val, ms int64, at int) zone {
	if s, ok := v.str(); ok {
		if !ianaName(s) {
			bail(at, "date-timezone-name", "date timezone %q", s)
		}
		secs, ok := r.zoneOffset(s, ms)
		if !ok {
			bail(at, "date-timezone-unknown", "date timezone %q", s) // Intl may still know it; liquidjs throws if not
		}
		if secs%60 != 0 {
			bail(at, "date-timezone-sub-minute", "date timezone %q with a sub-minute offset", s)
		}
		return zone{east: secs / 60, name: s, fixed: true}
	}
	f, ok := v.check(at).num(at)
	if !ok || f != math.Trunc(f) || math.Abs(f) > 1e6 {
		bail(at, "date-timezone-argument", "date timezone argument %v", v.any())
	}
	return zone{east: -int(f), fixed: true} // minutes west, as in getTimezoneOffset
}

func (r *renderer) zoneOffset(name string, ms int64) (int, bool) {
	t := time.UnixMilli(ms)
	if r.dialect != nil && r.dialect.ZoneOffset != nil {
		return r.dialect.ZoneOffset(name, t)
	}
	loc, ok := Location(name)
	if !ok {
		return 0, false
	}
	_, secs := t.In(loc).Zone()
	return secs, true
}

// Location is the IANA zone name as the date filter loads it, or false where Go can't
// load it or it's a name Go loads but JavaScript's Intl rejects (see ianaName).
// Locations are cached.
func Location(name string) (*time.Location, bool) {
	if !ianaName(name) {
		return nil, false
	}
	if l, ok := zones.Load(name); ok {
		return l.(*time.Location), true
	}
	l, err := time.LoadLocation(name)
	if err != nil {
		return nil, false
	}
	loc, _ := zones.LoadOrStore(name, l)
	return loc.(*time.Location), true
}

// ianaName rejects what Go's LoadLocation would load but Intl rejects: Local, Factory,
// and zoneinfo's lower-case and dotted support files.
func ianaName(s string) bool {
	if s == "" || s[0] < 'A' || s[0] > 'Z' || s == "Local" || s == "Factory" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', strings.IndexByte("_+-/", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// strftime appends liquidjs's strftime of the instant ms displayed in z, bailing once it
// has appended more than limit bytes (padding widths can make it far longer than format).
func strftime(dst []byte, ms int64, z zone, format string, limit, at int) []byte {
	limit += len(dst)
	disp := ms + int64(z.east)*60000
	d := time.UnixMilli(disp).UTC()
	if y := d.Year(); y < 1000 || y > 9999 {
		bail(at, "date-year-range", "date outside years 1000–9999") // liquidjs's %y and %C assume four digits
	}
	for i := 0; i < len(format); {
		j := strings.IndexByte(format[i:], '%')
		if j < 0 {
			return append(dst, format[i:]...)
		}
		dst = append(dst, format[i:i+j]...)
		i += j
		// A directive is %[-_0^#:]*[0-9]*[EO]? then any character but a newline.
		k := i + 1
		for k < len(format) && strings.IndexByte("-_0^#:", format[k]) >= 0 {
			k++
		}
		flags := format[i+1 : k]
		w := k
		for k < len(format) && format[k] >= '0' && format[k] <= '9' {
			k++
		}
		width := format[w:k]
		if k < len(format) && (format[k] == 'E' || format[k] == 'O') {
			k++
		}
		if k == len(format) || format[k] == '\n' {
			// liquidjs's regex backtracks onto a flag, digit or modifier, none of which
			// converts, so the text prints as written.
			dst = append(dst, '%')
			i++
			continue
		}
		_, size := utf8.DecodeRuneInString(format[k:])
		conv := format[k : k+size]
		k += size
		var scratch [32]byte
		ret, ok := strftimeConv(scratch[:0], d, disp, z, conv, flags, width, at)
		if !ok {
			dst = append(dst, format[i:k]...)
			i = k
			continue
		}
		i = k
		pad := byte('0')
		if strings.Contains("aAbBceklpP", conv) {
			pad = ' '
		}
		padWidth := 0
		switch {
		case width != "":
			padWidth = strWidth(width, at)
		case strings.Contains("deHIklmMSUW", conv):
			padWidth = 2
		case conv == "j" || conv == "L":
			padWidth = 3
		}
		if strings.Contains(flags, "^") {
			ret = bytes.ToUpper(ret)
		} else if strings.Contains(flags, "#") {
			if bytes.ContainsFunc(ret, func(c rune) bool { return c >= 'a' && c <= 'z' }) {
				ret = bytes.ToUpper(ret)
			} else {
				ret = bytes.ToLower(ret)
			}
		}
		if strings.Contains(flags, "_") {
			pad = ' '
		} else if strings.Contains(flags, "0") {
			pad = '0'
		}
		if strings.Contains(flags, "-") {
			padWidth = 0
		}
		if len(dst)+max(padWidth, len(ret)) > limit {
			bail(at, "memory-limit", "filters over the memory limit")
		}
		for range padWidth - len(ret) {
			dst = append(dst, pad)
		}
		dst = append(dst, ret...)
	}
	return dst
}

func strWidth(w string, at int) int {
	n, err := strconv.Atoi(w)
	if err != nil || n > 1024 {
		bail(at, "date-width", "date format width %s", w)
	}
	return n
}

// strftimeConv appends one of liquidjs's formatCodes to b; false means print the directive as is.
func strftimeConv(b []byte, d time.Time, disp int64, z zone, conv, flags, width string, at int) ([]byte, bool) {
	itoa := func(n int) []byte { return strconv.AppendInt(b, int64(n), 10) }
	h12 := d.Hour() % 12
	if h12 == 0 {
		h12 = 12
	}
	switch conv {
	case "a":
		return append(b, dayNames[d.Weekday()][:3]...), true
	case "A":
		return append(b, dayNames[d.Weekday()]...), true
	case "b", "h":
		return append(b, monthNames[d.Month()-1][:3]...), true
	case "B":
		return append(b, monthNames[d.Month()-1]...), true
	case "c", "x", "X":
		bail(at, "date-locale-format", "date %%%s, which prints with the ICU locale", conv)
	case "C":
		return itoa(d.Year() / 100), true
	case "d", "e":
		return itoa(d.Day()), true
	case "H", "k":
		return itoa(d.Hour()), true
	case "I", "l":
		return itoa(h12), true
	case "j":
		return itoa(d.YearDay()), true
	case "L":
		return itoa(d.Nanosecond() / 1e6), true
	case "m":
		return itoa(int(d.Month())), true
	case "M":
		return itoa(d.Minute()), true
	case "N":
		w := 9
		if width != "" {
			w = strWidth(width, at) // never 0: flags take a leading 0
		}
		s := itoa(d.Nanosecond() / 1e6)
		if len(s) > w {
			return s[:w], true
		}
		for range w - len(s) {
			s = append(s, '0')
		}
		return s, true
	case "p":
		if d.Hour() < 12 {
			return append(b, "AM"...), true
		}
		return append(b, "PM"...), true
	case "P":
		if d.Hour() < 12 {
			return append(b, "am"...), true
		}
		return append(b, "pm"...), true
	case "q":
		switch day := d.Day(); {
		case day >= 11 && day <= 13:
			return append(b, "th"...), true
		case day%10 == 1:
			return append(b, "st"...), true
		case day%10 == 2:
			return append(b, "nd"...), true
		case day%10 == 3:
			return append(b, "rd"...), true
		}
		return append(b, "th"...), true
	case "s":
		return strconv.AppendInt(b, int64(math.Floor(float64(disp+500)/1000)), 10), true // Math.round(ms / 1000)
	case "S":
		return itoa(d.Second()), true
	case "u":
		if d.Weekday() == 0 {
			return append(b, "7"...), true
		}
		return itoa(int(d.Weekday())), true
	case "U":
		return itoa(weekOfYear(d, 0)), true
	case "w":
		return itoa(int(d.Weekday())), true
	case "W":
		return itoa(weekOfYear(d, 1)), true
	case "y":
		return itoa(d.Year())[2:4], true
	case "Y":
		return itoa(d.Year()), true
	case "z":
		return tzOffset(b, z.east, strings.Contains(flags, ":")), true
	case "Z":
		if !z.fixed {
			bail(at, "date-zone-name", "date %%Z without a timezone, which prints the process's zone name")
		}
		if z.name != "" {
			return append(b, z.name...), true
		}
		return tzOffset(b, z.east, strings.Contains(flags, ":")), true
	case "t":
		return append(b, "\t"...), true
	case "n":
		return append(b, "\n"...), true
	case "%":
		return append(b, "%"...), true
	}
	return nil, false
}

func tzOffset(b []byte, east int, colon bool) []byte {
	sign := byte('+')
	if east < 0 {
		sign, east = '-', -east
	}
	b = pad2(append(b, sign), east/60)
	if colon {
		b = append(b, ':')
	}
	return pad2(b, east%60)
}

func pad2(b []byte, n int) []byte {
	if n < 10 {
		b = append(b, '0')
	}
	return strconv.AppendInt(b, int64(n), 10)
}

// weekOfYear is liquidjs's getWeekOfYear: weeks starting on startDay (0 Sunday, 1 Monday).
func weekOfYear(d time.Time, startDay int) int {
	now := d.YearDay() + startDay - int(d.Weekday())
	jan1 := time.Date(d.Year(), 1, 1, 0, 0, 0, 0, time.UTC).Weekday()
	then := 7 - int(jan1) + startDay
	return int(math.Floor(float64(now-then)/7)) + 1
}

// The layouts V8's fallback parser reads as it does, after legacyMs strips a weekday and a
// zone: day-month-year and month-day-year with month names, US numeric dates, year/month/day
// and year-month-day, each optionally followed by a 24- or 12-hour time, and asctime.
var legacyLayouts = func() []string {
	var ls []string
	for _, d := range []string{"2 Jan 2006", "2 January 2006", "Jan 2 2006", "Jan 2, 2006", "January 2 2006", "January 2, 2006", "1/2/2006", "2006/1/2"} {
		for _, t := range []string{"", " 15:04", " 15:04:05", " 3:04 PM", " 3:04:05 PM"} {
			ls = append(ls, d+t)
		}
	}
	for _, t := range []string{" 15:04", " 15:04:05", " 3:04 PM", " 3:04:05 PM"} {
		ls = append(ls, "2006-01-02"+t) // V8 reads one-digit hours and 12-hour times here too
	}
	return append(ls, "Jan 2 15:04:05 2006", "January 2 15:04:05 2006") // asctime, as Date#toString once printed
}()

var legacyShapes = func() []layoutShape {
	ss := make([]layoutShape, len(legacyLayouts))
	for i, l := range legacyLayouts {
		ss[i] = shapeOf(l)
	}
	return ss
}()

// layoutShape is what a string must share with a layout to parse with it, so legacyMs skips the
// layouts that can't match without paying for time.Parse's error. Commas don't count: Go reads
// one after seconds as a fractional-seconds separator.
type layoutShape struct {
	digit, slash, dash, pm bool
	colons                 int
}

func shapeOf(s string) layoutShape {
	return layoutShape{
		digit:  s != "" && '0' <= s[0] && s[0] <= '9',
		slash:  strings.IndexByte(s, '/') >= 0,
		dash:   strings.IndexByte(s, '-') >= 0,
		pm:     strings.HasSuffix(s, "AM") || strings.HasSuffix(s, "PM"),
		colons: strings.Count(s, ":"),
	}
}

// zoneOffsets are the zone names V8 knows, in minutes east of UTC.
var zoneOffsets = map[string]int{"UTC": 0, "UT": 0, "GMT": 0, "EST": -300, "EDT": -240, "CST": -360, "CDT": -300, "MST": -420, "MDT": -360, "PST": -480, "PDT": -420}

var weekdays = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// legacyMs parses the strings outside ISO 8601 that V8's Date.parse accepts and mist
// reproduces: an optional weekday, a date and time in one of legacyLayouts, and an
// optional zone (a name V8 knows, ±hhmm, or GMT±hhmm) and trailing (comment). Without a
// zone the time is UTC, as it is for V8 under TZ=UTC.
func legacyMs(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if strings.HasSuffix(s, ")") {
		i := strings.LastIndexByte(s, '(')
		if i < 0 || strings.ContainsAny(s[i+1:len(s)-1], "()") {
			return 0, false
		}
		s = strings.TrimSpace(s[:i]) // V8 skips parenthesized comments
	}
	off := 0
	if i := strings.LastIndexByte(s, ' '); i > 0 {
		if o, ok := zoneOffset(s[i+1:]); ok {
			if _, named := zoneOffsets[strings.ToUpper(s[i+1:])]; !named && !strings.Contains(s[:i], ":") {
				return 0, false // V8 rejects a numeric offset after a date with no time
			}
			s, off = strings.TrimSpace(s[:i]), o
		}
	}
	if word, rest, ok := strings.Cut(s, " "); ok && isWeekday(strings.TrimSuffix(word, ",")) {
		s = strings.TrimSpace(rest)
	}
	if t, ok := isoMs(s); ok && !strings.ContainsRune(s, 'T') {
		return t - int64(off)*60000, true // an ISO date and time with a space, then a zone
	}
	if n := len(s); n > 3 && (strings.EqualFold(s[n-3:], " am") || strings.EqualFold(s[n-3:], " pm")) {
		s = s[:n-2] + strings.ToUpper(s[n-2:])
	}
	shape := shapeOf(s)
	for i, l := range legacyLayouts {
		if legacyShapes[i] != shape {
			continue
		}
		if t, err := time.ParseInLocation(l, s, time.UTC); err == nil {
			return t.UnixMilli() - int64(off)*60000, true
		}
	}
	return 0, false
}

// zoneOffset reads a zone V8 knows: a name, ±hhmm, or GMT or UTC followed by ±hhmm.
func zoneOffset(z string) (int, bool) {
	if o, ok := zoneOffsets[strings.ToUpper(z)]; ok {
		return o, true
	}
	if len(z) > 3 && (strings.EqualFold(z[:3], "GMT") || strings.EqualFold(z[:3], "UTC")) {
		z = z[3:]
	}
	if len(z) != 5 || (z[0] != '+' && z[0] != '-') {
		return 0, false
	}
	h, ok1 := digits(z[1:3])
	m, ok2 := digits(z[3:])
	if !ok1 || !ok2 || h > 23 || m > 59 {
		return 0, false
	}
	if z[0] == '-' {
		return -(h*60 + m), true
	}
	return h*60 + m, true
}

func isWeekday(w string) bool {
	w = strings.ToLower(w)
	for _, d := range weekdays {
		if w == d || len(w) > 3 && strings.HasPrefix(w, d) && strings.HasSuffix(w, "day") {
			return true
		}
	}
	return false
}
