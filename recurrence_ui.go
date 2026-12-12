package main

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

type chosenWeekday struct {
	weekdayChoice
	Checked bool
}

type weeklyDraft struct {
	Days                    []chosenWeekday
	From, Until, Start, End string
}

type weeklyRuleView struct {
	ID                         int
	Label                      string
	Draft                      weeklyDraft
	SeriesOpen, OccurrenceOpen bool
	Date                       string
	Window                     windowDraft
	Exceptions                 []weeklyException
}

func weeklyAction(action string) bool {
	switch action {
	case "save-weekly", "remove-weekly", "move-occurrence", "skip-occurrence", "restore-occurrence":
		return true
	}
	return false
}

func weeklyDraftFor(rule weeklyRule) weeklyDraft {
	draft := weeklyDraft{From: rule.From, Until: rule.Until}
	if rule.ID != 0 {
		draft.Start, draft.End = clockLabel(rule.StartMinute), clockLabel(rule.EndMinute)
	}
	for _, day := range weekdays {
		draft.Days = append(draft.Days, chosenWeekday{day, rule.Days&day.Bit != 0})
	}
	return draft
}

func weeklyDraftFromPost(form url.Values) weeklyDraft {
	var mask int
	for _, day := range weekdays {
		if slices.Contains(form["weekday"], strconv.Itoa(day.Bit)) {
			mask |= day.Bit
		}
	}
	draft := weeklyDraftFor(weeklyRule{Days: mask, From: form.Get("from_date"), Until: form.Get("until_date")})
	draft.Start, draft.End = form.Get("start_time"), form.Get("end_time")
	return draft
}

func prepareWeeklyForms(data *page, s state, r *http.Request, message string) {
	data.NewWeekly = weeklyDraftFor(weeklyRule{From: civilDay(s.now).Format(calendarDate)})
	query, form := r.URL.Query(), r.PostForm
	selectedID, _ := strconv.Atoi(query.Get("series"))
	date := query.Get("occurrence")
	failedAction := ""
	if message != "" && weeklyAction(form.Get("action")) {
		failedAction = form.Get("action")
		selectedID, _ = strconv.Atoi(form.Get("id"))
		date = form.Get("occurrence_date")
		if selectedID == 0 && failedAction == "save-weekly" {
			data.NewWeekly = weeklyDraftFromPost(form)
			data.NewWeeklyOpen = true
		}
	}

	exceptions := make(map[int][]weeklyException)
	for _, exception := range s.weeklyExceptions {
		exceptions[exception.RuleID] = append(exceptions[exception.RuleID], exception)
	}
	for _, rule := range s.weeklyRules {
		row := weeklyRuleView{ID: rule.ID, Draft: weeklyDraftFor(rule), Exceptions: exceptions[rule.ID]}
		var names []string
		for _, day := range row.Draft.Days {
			if day.Checked {
				names = append(names, day.Name)
			}
		}
		row.Label = strings.Join(names, ", ") + " · " + row.Draft.Start + "–" + row.Draft.End
		slices.SortFunc(row.Exceptions, func(a, b weeklyException) int { return strings.Compare(a.Date, b.Date) })
		if selectedID == rule.ID {
			if failedAction == "save-weekly" {
				row.Draft = weeklyDraftFromPost(form)
			}
			row.OccurrenceOpen = date != "" || (failedAction != "" && failedAction != "save-weekly" && failedAction != "remove-weekly")
			row.SeriesOpen = !row.OccurrenceOpen
			row.Date = date
			if failedAction == "move-occurrence" {
				row.Window = windowDraft{Start: form.Get("start"), End: form.Get("end")}
			} else if day, err := parseWeeklyDateInput(date); err == nil && rule.contains(day) {
				if exception, found := s.weeklyExceptions[occurrenceKey{rule.ID, day.Format(calendarDate)}]; found {
					if !exception.Cancelled {
						row.Window = windowFields(exception.Window)
					}
				} else if window, ok := weeklyWindow(day, rule, s.now.Location()); ok {
					row.Window = windowFields(window)
				}
			}
		}
		data.Weekly = append(data.Weekly, row)
	}
}

func weeklyFormURL(base string, id int, date string) string {
	query := url.Values{"series": {strconv.Itoa(id)}}
	if date != "" {
		query.Set("occurrence", date)
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return fmt.Sprintf("%s%s%s#weekly-%d", base, sep, query.Encode(), id)
}

func showCivilDate(value string) string {
	if day, err := parseCivilDate(value); err == nil {
		return day.Format(dateOnly)
	}
	return value
}
