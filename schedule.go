package main

import (
	"net/url"
	"strings"
	"time"
)

const calendarDate = "2006-01-02"

type scheduleSelection struct {
	today    bool
	week     *time.Time
	calendar bool
	day      *time.Time
}

func parseSchedule(query url.Values) scheduleSelection {
	selection := scheduleSelection{calendar: query.Get("mode") == "calendar"}
	view := query.Get("view")
	switch view {
	case "today":
		selection.today = true
	case "week", "day":
		day, err := time.Parse(calendarDate, query.Get("date"))
		if err != nil || day.Year() < 1 {
			break
		}
		if view == "week" {
			monday := weekStart(day)
			selection.week = &monday
		} else if selection.calendar {
			selection.day = &day
		}
	}
	return selection
}

func (s scheduleSelection) url(path string) string {
	var query []string
	if s.calendar {
		query = append(query, "mode=calendar")
	}
	switch {
	case s.today:
		query = append(query, "view=today")
	case s.day != nil:
		query = append(query, "view=day", "date="+s.day.Format(calendarDate))
	case s.week != nil:
		query = append(query, "view=week", "date="+s.week.Format(calendarDate))
	}
	if len(query) > 0 {
		path += "?" + strings.Join(query, "&")
	}
	return path
}

type scheduleView struct {
	Today          bool
	First, Last    time.Time
	OtherWeek      bool
	Previous, Next string
	Days           []scheduleDay
	NextBlock      *block
}

type scheduleDay struct {
	Date   time.Time
	Blocks []scheduleBlock
}

type scheduleBlock struct {
	block
	EndsDay  bool
	Original block
}

func (b scheduleBlock) Minutes() int {
	return b.Original.minutesInPart(b.Start, b.End)
}

func (s scheduleSelection) view(now time.Time, blocks []block) scheduleView {
	today := civilDay(now)
	first, days := today, 1
	view := scheduleView{Today: s.today}
	if len(blocks) > 0 {
		view.NextBlock = &blocks[0]
	}
	if !s.today {
		currentWeek := weekStart(today)
		first, days = currentWeek, 7
		if s.week != nil {
			first = *s.week
		}
		view.OtherWeek = !first.Equal(currentWeek)
		if previous := first.AddDate(0, 0, -7); previous.Year() >= 1 {
			view.Previous = scheduleSelection{week: &previous}.url("/")
		}
		if next := first.AddDate(0, 0, 7); next.Year() <= 9999 {
			view.Next = scheduleSelection{week: &next}.url("/")
		}
	}
	view.First = first
	for i := 0; i < days; i++ {
		day := first.AddDate(0, 0, i)
		if day.Year() > 9999 {
			break
		}
		view.Last = day
		group := scheduleDay{Date: day}
		for _, window := range localDayWindows(day, now.Location()) {
			for _, original := range blocks {
				b := original
				b.Start = later(b.Start, window.Start).In(now.Location())
				b.End = earlier(b.End, window.End).In(now.Location())
				if b.Start.Before(b.End) {
					part := blockForDay(b, day, window.End)
					part.Original = original
					group.Blocks = append(group.Blocks, part)
				}
			}
		}
		if len(group.Blocks) > 0 {
			view.Days = append(view.Days, group)
		}
	}
	return view
}

// Calendar dates live in UTC for date arithmetic. Convert them to local
// instants only when finding the bounds for blocks.
func civilDay(t time.Time) time.Time {
	year, month, day := t.Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func weekStart(day time.Time) time.Time {
	offset := (int(day.Weekday()) + 6) % 7
	return day.AddDate(0, 0, -offset)
}

func localDayWindows(day time.Time, location *time.Location) []interval {
	return mergeWindows(localTimeWindows(day, day.AddDate(0, 0, 1), location))
}

func localTimeWindows(from, until time.Time, location *time.Location) []interval {
	// A clock change can skip a date or return to the preceding date.
	// Intersect each constant-offset interval with the requested wall time.
	const maxOffset = 24 * time.Hour
	limit := until.Add(maxOffset)
	var windows []interval
	for cursor := from.Add(-maxOffset).In(location); cursor.Before(limit); {
		_, offset := cursor.Zone()
		shift := -time.Duration(offset) * time.Second
		_, zoneEnd := cursor.ZoneBounds()
		if zoneEnd.IsZero() {
			zoneEnd = limit
		} else if !zoneEnd.After(cursor) {
			// Go's extrapolated zone rules can return a year boundary a day
			// early in a leap year. Resume the lookup on January 1.
			zoneEnd = time.Date(cursor.UTC().Year()+1, 1, 1, 0, 0, 0, 0, time.UTC)
		}
		zoneEnd = earlier(zoneEnd, limit)
		start := later(cursor, from.Add(shift))
		end := earlier(zoneEnd, until.Add(shift))
		if start.Before(end) {
			windows = append(windows, interval{Start: start, End: end})
		}
		cursor = zoneEnd.In(location)
	}
	return windows
}

func later(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

func earlier(a, b time.Time) time.Time {
	if a.After(b) {
		return b
	}
	return a
}

func blockForDay(b block, day, windowEnd time.Time) scheduleBlock {
	if !b.End.Equal(windowEnd) {
		return scheduleBlock{block: b}
	}
	endDate := civilDay(b.End)
	if endDate.Before(day) {
		// Display the endpoint on this date, using the offset just before the clock went back.
		name, offset := b.End.Add(-time.Nanosecond).Zone()
		b.End = b.End.In(time.FixedZone(name, offset))
	}
	return scheduleBlock{block: b, EndsDay: endDate.After(day)}
}

func dailySpan(b scheduleBlock) string {
	format, midnight, offsetFormat := "15:04", "24:00", "-07:00"
	if b.Start.Second() != 0 || b.End.Second() != 0 {
		format, midnight = "15:04:05", "24:00:00"
	}
	if b.EndsDay {
		return b.Start.Format(format) + "–" + midnight
	}
	_, startOffset := b.Start.Zone()
	_, endOffset := b.End.Zone()
	if startOffset != endOffset {
		if startOffset%60 != 0 || endOffset%60 != 0 {
			offsetFormat = "-07:00:00"
		}
		format += " (UTC" + offsetFormat + ")"
	}
	return b.Start.Format(format) + "–" + b.End.Format(format)
}
