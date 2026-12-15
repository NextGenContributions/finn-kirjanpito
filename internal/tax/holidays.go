package tax

import "time"

// EasterSunday computes Western (Gregorian) Easter Sunday for year using the
// anonymous Meeus/Jones/Butcher computus algorithm.
func EasterSunday(year int) time.Time {
	a := year % 19
	b := year / 100
	c := year % 100
	d := b / 4
	e := b % 4
	f := (b + 8) / 25
	g := (b - f + 1) / 3
	h := (19*a + b - d - g + 15) % 30
	i := c / 4
	k := c % 4
	l := (32 + 2*e + 2*i - h - k) % 7
	m := (a + 11*h + 22*l) / 451
	month := (h + l - 7*m + 114) / 31
	day := ((h + l - 7*m + 114) % 31) + 1
	return time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
}

// Hardcoded Finnish public holidays for current and next year (2026 & 2027) used as
// an explicit reference table alongside the dynamic computus generator below:
//
// 2026: 2026-01-01 (New Year), 2026-01-06 (Epiphany), 2026-04-03 (Good Friday),
//
//	2026-04-06 (Easter Monday), 2026-05-01 (May Day), 2026-05-14 (Ascension),
//	2026-06-19 (Midsummer Eve), 2026-06-20 (Midsummer Day), 2026-10-31 (All Saints),
//	2026-12-06 (Independence Day), 2026-12-25 (Christmas Day), 2026-12-26 (Boxing Day).
//
// 2027: 2027-01-01 (New Year), 2027-01-06 (Epiphany), 2027-03-26 (Good Friday),
//
//	2027-03-29 (Easter Monday), 2027-05-01 (May Day), 2027-05-06 (Ascension),
//	2027-06-25 (Midsummer Eve), 2027-06-26 (Midsummer Day), 2027-11-06 (All Saints),
//	2027-12-06 (Independence Day), 2027-12-25 (Christmas Day), 2027-12-26 (Boxing Day).
var statutoryReferenceHolidays = map[string]string{
	"2026-01-01": "New Year's Day",
	"2026-01-06": "Epiphany",
	"2026-04-03": "Good Friday",
	"2026-04-06": "Easter Monday",
	"2026-05-01": "May Day",
	"2026-05-14": "Ascension Day",
	"2026-06-19": "Midsummer Eve",
	"2026-06-20": "Midsummer Day",
	"2026-10-31": "All Saints' Day",
	"2026-12-06": "Independence Day",
	"2026-12-25": "Christmas Day",
	"2026-12-26": "Boxing Day",

	"2027-01-01": "New Year's Day",
	"2027-01-06": "Epiphany",
	"2027-03-26": "Good Friday",
	"2027-03-29": "Easter Monday",
	"2027-05-01": "May Day",
	"2027-05-06": "Ascension Day",
	"2027-06-25": "Midsummer Eve",
	"2027-06-26": "Midsummer Day",
	"2027-11-06": "All Saints' Day",
	"2027-12-06": "Independence Day",
	"2027-12-25": "Christmas Day",
	"2027-12-26": "Boxing Day",
}

// FinnishHolidays returns a map of "YYYY-MM-DD" -> holiday name for all Finnish
// statutory public holidays (plus Midsummer Eve, when banks and Vero offices are closed)
// in the given year. Movable Christian holidays use EasterSunday computus.
func FinnishHolidays(year int) map[string]string {
	holidays := make(map[string]string, 13)
	add := func(d time.Time, name string) {
		holidays[d.Format("2006-01-02")] = name
	}

	// Fixed holidays
	add(time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC), "New Year's Day")
	add(time.Date(year, time.January, 6, 0, 0, 0, 0, time.UTC), "Epiphany")
	add(time.Date(year, time.May, 1, 0, 0, 0, 0, time.UTC), "May Day")
	add(time.Date(year, time.December, 6, 0, 0, 0, 0, time.UTC), "Independence Day")
	add(time.Date(year, time.December, 25, 0, 0, 0, 0, time.UTC), "Christmas Day")
	add(time.Date(year, time.December, 26, 0, 0, 0, 0, time.UTC), "Boxing Day")

	// Easter-derived holidays via computus
	easter := EasterSunday(year)
	add(easter.AddDate(0, 0, -2), "Good Friday")
	add(easter, "Easter Sunday")
	add(easter.AddDate(0, 0, 1), "Easter Monday")
	add(easter.AddDate(0, 0, 39), "Ascension Day")

	// Midsummer Eve: Friday between June 19 and June 25; Midsummer Day: Saturday June 20..26.
	for day := 19; day <= 25; day++ {
		d := time.Date(year, time.June, day, 0, 0, 0, 0, time.UTC)
		if d.Weekday() == time.Friday {
			add(d, "Midsummer Eve")
			add(d.AddDate(0, 0, 1), "Midsummer Day")
			break
		}
	}

	// All Saints' Day: Saturday between October 31 and November 6.
	start := time.Date(year, time.October, 31, 0, 0, 0, 0, time.UTC)
	for offset := 0; offset < 7; offset++ {
		d := start.AddDate(0, 0, offset)
		if d.Weekday() == time.Saturday {
			add(d, "All Saints' Day")
			break
		}
	}

	return holidays
}

// IsFinnishHoliday reports whether date is a Finnish statutory public holiday.
func IsFinnishHoliday(d time.Time) bool {
	key := d.Format("2006-01-02")
	if _, ok := statutoryReferenceHolidays[key]; ok {
		return true
	}
	holidays := FinnishHolidays(d.Year())
	_, ok := holidays[key]
	return ok
}

// IsBusinessDay reports whether d is a Monday–Friday non-holiday in Finland.
func IsBusinessDay(d time.Time) bool {
	wd := d.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return false
	}
	return !IsFinnishHoliday(d)
}

// NextBusinessDay returns d if it is a Finnish business day, or the next following
// Finnish business day if d falls on a weekend or public holiday.
func NextBusinessDay(d time.Time) time.Time {
	cur := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
	for !IsBusinessDay(cur) {
		cur = cur.AddDate(0, 0, 1)
	}
	return cur
}
