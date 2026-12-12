package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCalendarDisplaysDeadlinesWithoutChangingTasks(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "personal.db"), false)
	s.now = func() time.Time { return time.Date(2023, 12, 31, 17, 0, 0, 0, time.Local) }
	h := s.handler()
	for revision, task := range []struct{ title, deadline, minutes string }{
		{"Прочитать главу", "31/12/2023 23:59", "15"},
		{"Закрытая задача", "31/12/2023 23:45", "0"},
		{"Начать проект", "01/01/2024 00:00", "45"},
		{"Проверить конспект", "01/01/2024 00:15", "20"},
		{"Сдать проект", "08/01/2024 19:15", "30"},
	} {
		if status := postForm(h, revision, url.Values{"action": {"save-task"}, "title": {task.title},
			"deadline": {task.deadline}, "minutes": {task.minutes}, "category": {"Учёба"}}); status != http.StatusSeeOther {
			t.Fatalf("saving from the form: got HTTP %d", status)
		}
	}
	get := func(target string, want ...string) string {
		t.Helper()
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, target, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: got HTTP %d: %s", target, response.Code, response.Body)
		}
		body := response.Body.String()
		for _, fragment := range want {
			if !strings.Contains(body, fragment) {
				t.Errorf("GET %s: missing %q", target, fragment)
			}
		}
		return body
	}

	form := get("/", `aria-current="page">Форма</a>`, `<summary>Добавить задачу</summary>`,
		`href="/?mode=calendar">Календарь</a>`, "На этой неделе блоков нет.",
		"<h3>Завершённые задачи</h3>", "<li><strong>Закрытая задача</strong>")
	if strings.Contains(form, `class="deadline-table`) || strings.Contains(form, "data-task-day") {
		t.Fatal("form mode should show the regular schedule and task form")
	}

	week := get("/?mode=calendar", `aria-current="page">Календарь</a>`,
		"25/12/2023 — 31/12/2023", "23:59</time> Прочитать главу",
		`href="/?mode=calendar&amp;view=week&amp;date=2024-01-01"`)
	if strings.Contains(week, "Начать проект") {
		t.Fatal("Monday belongs to the next week")
	}
	if strings.Contains(week, "Закрытая задача") {
		t.Fatal("a completed task should not appear in the calendar")
	}
	if rows := strings.Count(week, `<tr data-hour="`); rows != 24 {
		t.Fatalf("got %d hour rows, want 24", rows)
	}
	if headings := strings.Count(week, `scope="col"`); headings != 8 {
		t.Fatalf("got %d column headings, want the time column plus seven days", headings)
	}
	nextWeek := get("/?mode=calendar&view=week&date=2024-01-02", "01/01/2024 — 07/01/2024",
		`href="/?view=week&amp;date=2024-01-01">Форма</a>`,
		`href="/?mode=calendar&amp;view=day&amp;date=2024-01-01">Понедельник, 01/01/2024</a>`,
		"Учёба", "Не хватает 45 мин до дедлайна")
	for _, absent := range []string{"<form", "value=\"save-task\"", "Прочитать главу", "Сдать проект"} {
		if strings.Contains(nextWeek, absent) {
			t.Errorf("calendar should omit %q", absent)
		}
	}
	_, hour, found := strings.Cut(nextWeek, `<tr data-hour="0">`)
	row, _, closed := strings.Cut(hour, "</tr>")
	if !found || !closed || !strings.Contains(row, "00:00</time> Начать проект") ||
		!strings.Contains(row, "00:15</time> Проверить конспект") {
		t.Fatal("deadlines in the same hour should be displayed as separate cards in that slot")
	}
	day := get("/?mode=calendar&view=day&date=2024-01-01", "Понедельник, 01/01/2024",
		`href="/?mode=calendar&amp;view=day&amp;date=2023-12-31"`,
		`href="/?mode=calendar&amp;view=day&amp;date=2024-01-02"`)
	if headings := strings.Count(day, `scope="col"`); headings != 2 {
		t.Fatalf("day view has %d column headings, want two", headings)
	}
	get("/?mode=calendar&view=today", "Воскресенье, 31/12/2023", "23:59</time> Прочитать главу")
	get("/?mode=calendar&view=day&date=2024-01-02", "На этот период дедлайнов нет.")
	get("/?mode=calendar&view=day&date=2024-02-30", "25/12/2023 — 31/12/2023")
	get("/?mode=calendar&view=week&date=2024-01-08", "19:15</time> Сдать проект")

	change := submitForm(h, "/change?mode=calendar", 5,
		url.Values{"action": {"remove-window"}, "id": {"1"}})
	if change.Code != http.StatusForbidden {
		t.Fatalf("calendar write: got HTTP %d", change.Code)
	}
	data := testSnapshot(t, s)
	if data.revision != 5 || len(data.tasks) != 5 || len(data.windows) != 0 || len(data.history) != 0 {
		t.Fatalf("viewing the calendar must not write to the database: %+v", data)
	}
}

func TestTodayInCalendarUsesLocalClock(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "demo.db"), true)
	s.now = func() time.Time { return fixtureClock().AddDate(0, 0, 1) }
	h := s.handler()
	response := httptest.NewRecorder()
	h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/?mode=calendar&view=today", nil))
	body := response.Body.String()
	if response.Code != http.StatusOK || !strings.Contains(body, "Вторник, 01/12/2026") ||
		!strings.Contains(body, "19:00</time> Подготовить черновик") || strings.Contains(body, "<form") ||
		strings.Contains(body, "Решить тренировочные задачи") {
		t.Fatal("calendar should show deadlines on the demo date without mutation controls")
	}
}

func TestCalendarDateLimitsAndLocalSlots(t *testing.T) {
	for _, target := range []struct {
		date string
		days int
	}{
		{"0001-01-01", 7}, {"9999-12-31", 5},
	} {
		selection := parseSchedule(url.Values{"mode": {"calendar"}, "view": {"week"}, "date": {target.date}})
		view := buildCalendar(selection, time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), nil, nil)
		if len(view.Days) != target.days || view.Last.Year() > 9999 ||
			(view.First.Year() == 1 && view.Previous != "") || (view.Last.Year() == 9999 && view.Next != "") {
			t.Fatalf("invalid year-bound navigation: %v to %v (%s, %s)", view.First, view.Last, view.Previous, view.Next)
		}
	}
	loc := time.FixedZone("UTC+05:30", 5*60*60+30*60)
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, loc)
	deadline := time.Date(2023, 12, 31, 18, 45, 0, 0, time.UTC)
	view := buildCalendar(scheduleSelection{calendar: true, today: true}, now,
		[]outcome{{task: task{Deadline: deadline, Remaining: 15}}}, nil)
	if slot := view.Hours[0].Cells[0].Deadlines; len(slot) != 1 || slot[0].Deadline.Format(dateInput) != "01/01/2024 00:15" {
		t.Fatalf("deadline should appear in the local day and hour: %v", slot)
	}
}

func TestCalendarShowsAvailabilityByHour(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "availability.db"), false)
	s.now = func() time.Time { return time.Date(2023, 12, 31, 22, 30, 0, 0, time.Local) }
	h := s.handler()
	for revision, window := range []struct{ start, end string }{
		{"01/01/2024 00:05", "01/01/2024 00:25"},
		{"31/12/2023 23:40", "01/01/2024 00:10"},
		{"01/01/2024 00:35", "01/01/2024 00:45"},
		{"01/01/2024 17:15", "01/01/2024 18:45"},
		{"01/01/2024 17:20", "01/01/2024 17:45"},
		{"01/01/2024 18:40", "01/01/2024 19:00"},
	} {
		if status := postForm(h, revision, url.Values{"action": {"save-window"}, "start": {window.start}, "end": {window.end}}); status != http.StatusSeeOther {
			t.Fatalf("saving availability: got HTTP %d", status)
		}
	}
	if status := postForm(h, 6, url.Values{"action": {"save-task"}, "title": {"Проверить план"},
		"deadline": {"01/01/2024 17:30"}, "minutes": {"15"}}); status != http.StatusSeeOther {
		t.Fatalf("saving a task: got HTTP %d", status)
	}

	get := func(path string) string {
		t.Helper()
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: got HTTP %d: %s", path, response.Code, response.Body)
		}
		return response.Body.String()
	}
	row := func(body string, hour int, spans ...string) string {
		t.Helper()
		_, after, found := strings.Cut(body, `<tr data-hour="`+strconv.Itoa(hour)+`">`)
		text, _, closed := strings.Cut(after, "</tr>")
		if !found || !closed || strings.Count(text, "Свободно") != len(spans) {
			t.Fatalf("hour %d: expected %d availability entries, got %q", hour, len(spans), text)
		}
		for _, span := range spans {
			if !strings.Contains(text, span) {
				t.Errorf("hour %d: missing %q", hour, span)
			}
		}
		return text
	}

	thisWeek := get("/?mode=calendar")
	row(thisWeek, 23, "23:40–24:00")
	row(thisWeek, 0)
	if !strings.Contains(thisWeek, `data-start-hour="22"`) {
		t.Fatal("a period with availability but no deadlines should start near its first window")
	}
	nextWeek := get("/?mode=calendar&view=week&date=2024-01-01")
	row(nextWeek, 0, "00:00–00:25", "00:35–00:45")
	if hour := row(nextWeek, 17, "17:15–18:00"); !strings.Contains(hour, "17:30</time> Проверить план") {
		t.Fatal("availability and deadline should both appear in the hour")
	}
	row(nextWeek, 18, "18:00–19:00")
	row(nextWeek, 19)
	row(nextWeek, 23)
	if data := testSnapshot(t, s); data.revision != 7 || len(data.windows) != 6 {
		t.Fatalf("calendar should only read the configured windows: %+v", data)
	}
	firstID := testSnapshot(t, s).windows[0].ID
	edit := url.Values{"action": {"save-window"},
		"start": {"01/01/2024 00:05"}, "end": {"01/01/2024 00:30"}}
	for _, invalid := range []string{"", "invalid", "-1", "0", "21474836480000000000"} {
		edit.Set("id", invalid)
		if status := postForm(h, 7, edit); status != http.StatusBadRequest {
			t.Fatalf("invalid edit ID %q: got HTTP %d", invalid, status)
		}
	}
	edit.Set("id", strconv.Itoa(firstID))
	edit.Set("end", edit.Get("start"))
	if status := postForm(h, 7, edit); status != http.StatusBadRequest {
		t.Fatalf("zero-length interval: got HTTP %d", status)
	}
	edit.Set("end", "01/01/2024 00:30")
	if status := postForm(h, 7, edit); status != http.StatusSeeOther {
		t.Fatalf("editing availability: got HTTP %d", status)
	}
	row(get("/?mode=calendar&view=day&date=2024-01-01"), 0, "00:00–00:30", "00:35–00:45")
	if status := postForm(h, 8, url.Values{"action": {"remove-window"}, "id": {strconv.Itoa(firstID)}}); status != http.StatusSeeOther {
		t.Fatalf("removing availability: got HTTP %d", status)
	}
	row(get("/?mode=calendar&view=day&date=2024-01-01"), 0, "00:00–00:10", "00:35–00:45")
}

func TestCalendarShowsSubminuteAvailability(t *testing.T) {
	loc := time.FixedZone("UTC+01:20", 80*60)
	now := time.Date(1937, 7, 1, 12, 0, 0, 0, loc)
	start := time.Date(1937, 7, 1, 0, 0, 28, 0, loc)
	end := time.Date(1937, 7, 1, 0, 1, 0, 0, loc)
	view := buildCalendar(scheduleSelection{calendar: true, today: true}, now, nil,
		[]interval{{Start: start, End: end}})
	if slot := availabilityLabels(view.Hours[0].Cells[0]); !slices.Equal(slot, []string{"00:00:28–00:01:00"}) {
		t.Fatalf("show the actual time of a partial minute: %v", slot)
	}
}

func TestCalendarAvailabilityCoversOnlyTheViewedPeriod(t *testing.T) {
	monday := time.Date(2024, 2, 26, 0, 0, 0, 0, time.UTC)
	sunday := monday.AddDate(0, 0, 6)
	view := buildCalendar(scheduleSelection{calendar: true, week: &monday}, monday, nil,
		[]interval{{Start: monday.Add(-time.Minute), End: sunday.AddDate(0, 0, 1).Add(time.Minute)}})
	if len(view.Days) != 7 || view.Days[3].Date.Day() != 29 {
		t.Fatalf("a week that contains leap day should show seven columns: %v", view.Days)
	}
	for hour, row := range view.Hours {
		end := strconv.Itoa(hour + 1)
		if len(end) == 1 {
			end = "0" + end
		}
		for day, cell := range row.Cells {
			if expected := row.Label + "–" + end + ":00"; !slices.Equal(availabilityLabels(cell), []string{expected}) {
				t.Errorf("day %d hour %d: got %v, want %q", day, hour, cell.FreeTime, expected)
			}
		}
	}
}

func TestCalendarAvailabilityDuringClockChanges(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, startUTC string
		expected       map[int][]string
	}{
		{"skipped hour", "2024-03-10T06:30:00Z", map[int][]string{
			1: {"01:30–02:00"}, 3: {"03:00–03:30"},
		}},
		{"repeated hour", "2024-11-03T05:30:00Z", map[int][]string{
			1: {"01:30–02:00 (UTC-04:00)", "01:00–01:30 (UTC-05:00)"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start, err := time.Parse(time.RFC3339, tc.startUTC)
			if err != nil {
				t.Fatal(err)
			}
			view := buildCalendar(scheduleSelection{calendar: true, today: true}, start.In(loc), nil,
				[]interval{{Start: start, End: start.Add(time.Hour)}})
			for hour, row := range view.Hours {
				if got := availabilityLabels(row.Cells[0]); !slices.Equal(got, tc.expected[hour]) {
					t.Errorf("hour %d got %v, want %v", hour, got, tc.expected[hour])
				}
			}
		})
	}
}

func availabilityLabels(cell calendarCell) []string {
	var labels []string
	for _, entry := range cell.FreeTime {
		labels = append(labels, entry.Label)
	}
	return labels
}
