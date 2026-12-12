package main

import (
	"fmt"
	"sort"
	"time"
)

type calendarView struct {
	Today, SingleDay, HasDeadlines bool
	First, Last                    time.Time
	TodayURL, WeekURL, CurrentWeek string
	Previous, Next                 string
	Days                           []calendarDay
	Hours                          [24]calendarHour
	InitialHour                    int
}

type calendarDay struct {
	Date time.Time
	URL  string
}

type calendarHour struct {
	Hour  int
	Label string
	Cells []calendarCell
}

type calendarCell struct {
	Deadlines []outcome
	FreeTime  []calendarFreeTime
	Slot      string
	AddURL    string
}

type calendarFreeTime struct {
	Label, EditURL  string
	Start, End      time.Time
	RecurrenceLabel string
}

const calendarSlotFormat = "2006-01-02T15:04"

func calendarRange(selection scheduleSelection, now time.Time) (time.Time, int) {
	switch {
	case selection.today:
		return civilDay(now), 1
	case selection.day != nil:
		return *selection.day, 1
	case selection.week != nil:
		return *selection.week, 7
	default:
		return weekStart(civilDay(now)), 7
	}
}

func buildCalendar(selection scheduleSelection, now time.Time, activeTasks []outcome, availability []interval) calendarView {
	currentWeek := weekStart(civilDay(now))
	first, days := calendarRange(selection, now)
	view := calendarView{
		Today: selection.today, TodayURL: scheduleSelection{calendar: true, today: true}.url("/"),
	}
	view.First = first
	view.SingleDay = days == 1
	week := weekStart(first)
	if week.Equal(currentWeek) {
		view.WeekURL = scheduleSelection{calendar: true}.url("/")
	} else {
		view.WeekURL = scheduleSelection{calendar: true, week: &week}.url("/")
		view.CurrentWeek = scheduleSelection{calendar: true}.url("/")
	}

	if date := first.AddDate(0, 0, -days); date.Year() >= 1 {
		view.Previous = calendarPeriodURL(date, view.SingleDay)
	}
	if date := first.AddDate(0, 0, days); date.Year() <= 9999 {
		view.Next = calendarPeriodURL(date, view.SingleDay)
	}

	columns := make(map[time.Time]int, days)
	for i := 0; i < days; i++ {
		date := first.AddDate(0, 0, i)
		if date.Year() > 9999 {
			break
		}
		columns[date] = len(view.Days)
		view.Days = append(view.Days, calendarDay{Date: date, URL: calendarPeriodURL(date, true)})
		view.Last = date
	}
	for hour := range view.Hours {
		view.Hours[hour] = calendarHour{
			Hour: hour, Label: fmt.Sprintf("%02d:00", hour), Cells: make([]calendarCell, len(view.Days)),
		}
	}
	earliestHour := len(view.Hours)
	for _, task := range activeTasks {
		task.Deadline = task.Deadline.In(now.Location())
		column, visible := columns[civilDay(task.Deadline)]
		if !visible {
			continue
		}
		hour := task.Deadline.Hour()
		cell := &view.Hours[hour].Cells[column]
		cell.Deadlines = append(cell.Deadlines, task)
		earliestHour = min(earliestHour, hour)
	}
	view.HasDeadlines = earliestHour < len(view.Hours)
	earliestHour = min(earliestHour, view.populateCells(now.Location(), availability, selection))
	view.InitialHour = 8
	if earliestHour < len(view.Hours) {
		view.InitialHour = max(0, earliestHour-1)
	}
	return view
}

func (v *calendarView) populateCells(location *time.Location, availability []interval, selection scheduleSelection) int {
	free := mergeWindows(availability)
	earliestHour := len(v.Hours)
	base := selection.url("/")
	for column, day := range v.Days {
		for hour := range v.Hours {
			wallTime := day.Date.Add(time.Duration(hour) * time.Hour)
			slots := localTimeWindows(wallTime, wallTime.Add(time.Hour), location)
			cell := &v.Hours[hour].Cells[column]
			cell.Slot = wallTime.Format(calendarSlotFormat)
			if _, selectable := firstCalendarMinute(slots, location); selectable {
				cell.AddURL = base + "&edit=add&slot=" + cell.Slot + "#calendar-editor"
			}
			for _, slot := range slots {
				first := sort.Search(len(free), func(i int) bool { return free[i].End.After(slot.Start) })
				for _, window := range free[first:] {
					if !window.Start.Before(slot.End) {
						break
					}
					start := later(window.Start, slot.Start).In(location)
					end := earlier(window.End, slot.End)
					cell.FreeTime = append(cell.FreeTime, calendarFreeTime{
						Label:   availabilityLabel(start, end, len(slots) > 1),
						EditURL: fmt.Sprintf("%s&edit=window&from=%d&until=%d#calendar-editor", base, start.Unix(), end.Unix()),
						Start:   start, End: end,
					})
					earliestHour = min(earliestHour, hour)
				}
			}
		}
	}
	return earliestHour
}

func (v *calendarView) markRecurring(occurrences []weeklyOccurrence) {
	if len(occurrences) == 0 {
		return
	}
	windows := make([]interval, 0, len(occurrences))
	for _, occurrence := range occurrences {
		windows = append(windows, occurrence.Window)
	}
	windows = mergeWindows(windows)
	for _, hour := range v.Hours {
		for _, cell := range hour.Cells {
			for i := range cell.FreeTime {
				mark := &cell.FreeTime[i]
				first := sort.Search(len(windows), func(i int) bool { return windows[i].End.After(mark.Start) })
				if first < len(windows) && windows[first].Start.Before(mark.End) {
					mark.RecurrenceLabel = "Еженедельно"
					if windows[first].Start.After(mark.Start) || windows[first].End.Before(mark.End) {
						mark.RecurrenceLabel = "Часть окна повторяется"
					}
				}
			}
		}
	}
}

func availabilityLabel(start, end time.Time, showOffset bool) string {
	// Use the offset of this part of the slot for both endpoints, including
	// an endpoint at the exact instant the clock changes.
	_, offset := start.Zone()
	wallEnd := end.UTC().Add(time.Duration(offset) * time.Second)
	format, midnight := "15:04", "24:00"
	if start.Second() != 0 || wallEnd.Second() != 0 {
		format, midnight = "15:04:05", "24:00:00"
	}
	endLabel := wallEnd.Format(format)
	if wallEnd.Day() != start.Day() {
		endLabel = midnight
	}
	label := start.Format(format) + "–" + endLabel
	if showOffset {
		offsetFormat := "-07:00"
		if offset%60 != 0 {
			offsetFormat = "-07:00:00"
		}
		label += " (UTC" + start.Format(offsetFormat) + ")"
	}
	return label
}

func calendarPeriodURL(date time.Time, singleDay bool) string {
	selection := scheduleSelection{calendar: true}
	if singleDay {
		selection.day = &date
	} else {
		monday := weekStart(date)
		selection.week = &monday
	}
	return selection.url("/")
}
