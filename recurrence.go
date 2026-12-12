package main

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"time"
)

const clockInput = "15:04"

var weekdays = [...]weekdayChoice{
	{1, "Пн"}, {2, "Вт"}, {4, "Ср"}, {8, "Чт"}, {16, "Пт"}, {32, "Сб"}, {64, "Вс"},
}

type weekdayChoice struct {
	Bit  int
	Name string
}

type weeklyRule struct {
	ID, Days               int
	From, Until            string
	StartMinute, EndMinute int
}

func (r weeklyRule) contains(day time.Time) bool {
	date := day.Format(calendarDate)
	bit := 1 << ((int(day.Weekday()) + 6) % 7)
	return r.Days&bit != 0 && date >= r.From && (r.Until == "" || date <= r.Until)
}

type occurrenceKey struct {
	RuleID int
	Date   string
}

type weeklyException struct {
	occurrenceKey
	Window    interval
	Cancelled bool
}

type weeklyOccurrence struct {
	occurrenceKey
	Window interval
}

func parseCivilDate(value string) (time.Time, error) {
	date, err := time.Parse(calendarDate, value)
	if err != nil || date.Year() < 1 || date.Format(calendarDate) != value {
		return time.Time{}, formError("Выбери корректную дату")
	}
	return date, nil
}

func parseWeeklyDateInput(value string) (time.Time, error) {
	if date, err := time.Parse(dateOnly, value); err == nil && date.Year() >= 1 && date.Format(dateOnly) == value {
		return date, nil
	}
	return parseCivilDate(value)
}

func parseClock(value string) (int, error) {
	clock, err := time.Parse(clockInput, value)
	if err != nil || clock.Format(clockInput) != value {
		return 0, formError("Укажи время в формате ЧЧ:ММ")
	}
	return clock.Hour()*60 + clock.Minute(), nil
}

func clockLabel(minutes int) string {
	return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60)
}

func parseWeeklyRule(form url.Values, id int) (weeklyRule, error) {
	r := weeklyRule{ID: id, From: form.Get("from_date"), Until: form.Get("until_date")}
	for _, raw := range form["weekday"] {
		bit, err := strconv.Atoi(raw)
		if err != nil || !slices.ContainsFunc(weekdays[:], func(day weekdayChoice) bool { return day.Bit == bit }) {
			return weeklyRule{}, formError("Выбери корректные дни недели")
		}
		r.Days |= bit
	}
	if r.Days == 0 {
		return weeklyRule{}, formError("Выбери хотя бы один день недели")
	}
	from, err := parseWeeklyDateInput(r.From)
	if err != nil {
		return weeklyRule{}, err
	}
	r.From = from.Format(calendarDate)
	if r.Until != "" {
		until, err := parseWeeklyDateInput(r.Until)
		if err != nil {
			return weeklyRule{}, err
		}
		if until.Before(from) {
			return weeklyRule{}, formError("Дата окончания должна быть не раньше даты начала")
		}
		r.Until = until.Format(calendarDate)
	}
	if r.StartMinute, err = parseClock(form.Get("start_time")); err != nil {
		return weeklyRule{}, err
	}
	if r.EndMinute, err = parseClock(form.Get("end_time")); err != nil {
		return weeklyRule{}, err
	}
	if r.StartMinute == r.EndMinute {
		return weeklyRule{}, formError("Начало и конец окна должны различаться")
	}
	return r, nil
}

func weeklyWindow(day time.Time, rule weeklyRule, location *time.Location) (interval, bool) {
	endDay := day
	if rule.EndMinute < rule.StartMinute {
		endDay = day.AddDate(0, 0, 1)
	}
	if endDay.Year() > 9999 {
		return interval{}, false
	}
	at := func(date time.Time, minutes int) (time.Time, bool) {
		wall := date.Add(time.Duration(minutes) * time.Minute).Format(dateInput)
		instant, err := time.ParseInLocation(dateInput, wall, location)
		return instant, err == nil && instant.Format(dateInput) == wall
	}
	start, startOK := at(day, rule.StartMinute)
	end, endOK := at(endDay, rule.EndMinute)
	return interval{Start: start, End: end}, startOK && endOK && start.Before(end)
}

// from and until are local calendar dates represented in UTC. Include the
// preceding date because an overnight occurrence can extend into the view.
func (s state) occurrences(from, until time.Time) []weeklyOccurrence {
	if !from.Before(until) {
		return nil
	}
	var occurrences []weeklyOccurrence
	location := s.now.Location()
	fromDate, untilDate := from.AddDate(0, 0, -1), until
	for _, rule := range s.weeklyRules {
		start, _ := time.Parse(calendarDate, rule.From)
		start = later(start, fromDate)
		end := untilDate
		if rule.Until != "" {
			last, _ := time.Parse(calendarDate, rule.Until)
			end = earlier(end, last.AddDate(0, 0, 1))
		}
		for weekday := range weekdays {
			if rule.Days&weekdays[weekday].Bit == 0 {
				continue
			}
			offset := (weekday - (int(start.Weekday())+6)%7 + 7) % 7
			for day := start.AddDate(0, 0, offset); day.Before(end) && day.Year() <= 9999; day = day.AddDate(0, 0, 7) {
				key := occurrenceKey{rule.ID, day.Format(calendarDate)}
				if _, replaced := s.weeklyExceptions[key]; replaced {
					continue
				}
				if window, ok := weeklyWindow(day, rule, location); ok {
					occurrences = append(occurrences, weeklyOccurrence{key, window})
				}
			}
		}
	}
	// The dates at the endpoints alone can miss a day visited during a
	// clock rollback across midnight.
	var period []interval
	if len(s.weeklyExceptions) > 0 {
		period = localTimeWindows(from, until, location)
	}
	for key, exception := range s.weeklyExceptions {
		if !exception.Cancelled && slices.ContainsFunc(period, func(bounds interval) bool {
			return exception.Window.Start.Before(bounds.End) && exception.Window.End.After(bounds.Start)
		}) {
			occurrences = append(occurrences, weeklyOccurrence{key, exception.Window})
		}
	}
	slices.SortFunc(occurrences, func(a, b weeklyOccurrence) int {
		if order := a.Window.Start.Compare(b.Window.Start); order != 0 {
			return order
		}
		if a.RuleID != b.RuleID {
			return a.RuleID - b.RuleID
		}
		if a.Date < b.Date {
			return -1
		}
		if a.Date > b.Date {
			return 1
		}
		return 0
	})
	return occurrences
}

func (s state) calendarAvailability(from, until time.Time) []interval {
	windows := slices.Clone(s.windows)
	for _, occurrence := range s.occurrences(from, until) {
		windows = append(windows, occurrence.Window)
	}
	return windows
}

func (s state) planWithRecurrence(pins []block) plan {
	until := s.now
	for _, task := range s.tasks {
		if task.Remaining > 0 {
			until = later(until, task.Deadline)
		}
	}
	if !s.now.Before(until) {
		return buildPlan(s.now, s.tasks, nil)
	}
	from := civilDay(s.now)
	// Grow the search only while a task could still use more time. The
	// farthest active deadline remains the limit for the full calculation.
	for days := 14; ; days *= 2 {
		horizon := earlier(until, s.now.AddDate(0, 0, days))
		windows := s.calendarAvailability(from, civilDay(horizon).AddDate(0, 0, 1))
		for i := range windows {
			windows[i].End = earlier(windows[i].End, horizon)
		}
		result := buildPlanAroundPins(s.now, s.tasks, unworkedWindows(windows, s.history), pins)
		if horizon.Equal(until) || !slices.ContainsFunc(result.Outcomes, func(row outcome) bool {
			return row.Missing > 0 && row.Deadline.After(horizon)
		}) {
			return result
		}
	}
}
