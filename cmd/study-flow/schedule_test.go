package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestScheduleViewsAcrossNewYear(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "personal.db"), false)
	s.now = func() time.Time { return time.Date(2023, 12, 31, 21, 0, 0, 0, time.Local) }
	h := s.handler()
	for revision, values := range []url.Values{
		{"action": {"save-task"}, "title": {"План на каникулы"}, "deadline": {"02/01/2024 19:00"}, "minutes": {"100"}},
		{"action": {"save-window"}, "start": {"31/12/2023 23:30"}, "end": {"01/01/2024 00:30"}},
		{"action": {"save-window"}, "start": {"02/01/2024 18:00"}, "end": {"02/01/2024 18:30"}},
	} {
		if got := postForm(h, revision, values); got != http.StatusSeeOther {
			t.Fatalf("%v: got HTTP %d", values, got)
		}
	}
	get := func(path string, want ...string) string {
		t.Helper()
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: got %d: %s", path, response.Code, response.Body)
		}
		body := response.Body.String()
		for _, fragment := range append(want, "Не хватает 10 мин до дедлайна") {
			if !strings.Contains(body, fragment) {
				t.Errorf("GET %s: expected %q", path, fragment)
			}
		}
		return body
	}

	thisWeek := get("/", "25/12/2023 — 31/12/2023", "Воскресенье, 31/12/2023", "23:30–24:00 · 30 мин",
		`href="/?view=week&amp;date=2024-01-01"`)
	if strings.Contains(thisWeek, "00:00–00:30 · 30 мин") {
		t.Fatal("Monday's portion should be in the following week")
	}
	today := get("/?view=today&date=2024-01-01",
		`aria-current="page">Сегодня</a>`, "Воскресенье, 31/12/2023", "23:30–24:00 · 30 мин",
		`action="/change?view=today"`)
	if strings.Contains(today, "Переход между неделями") || strings.Contains(today, "00:00–00:30 · 30 мин") {
		t.Fatal("today should contain only Sunday's portion")
	}
	next := get("/?view=week&date=2024-01-02", "01/01/2024 — 07/01/2024",
		"Понедельник, 01/01/2024", "00:00–00:30 · 30 мин", "Вторник, 02/01/2024", "18:00–18:30 · 30 мин",
		`action="/change?view=week&amp;date=2024-01-01"`, "Текущая неделя",
		`href="/?view=week&amp;date=2023-12-25"`, `href="/?view=week&amp;date=2024-01-08"`)
	if strings.Contains(next, "23:30–24:00 · 30 мин") {
		t.Fatal("Sunday's portion must not appear in the following week")
	}
	get("/?view=week&date=2024-02-30", "25/12/2023 — 31/12/2023")
	get("/?view=week&date=2024-01-08", "На этой неделе блоков нет.", "31/12/2023 23:30–01/01/2024 00:30")

	invalid := submitForm(h, "/change?view=week&date=2024-01-01", 3, url.Values{"action": {"save-window"}})
	if invalid.Code != http.StatusBadRequest || !strings.Contains(invalid.Body.String(), "01/01/2024 — 07/01/2024") {
		t.Fatal("invalid edit should keep the selected week")
	}
	shownAt := strconv.FormatInt(s.now().Unix(), 10)
	response := submitForm(h, "/change?view=week&date=2024-01-01", 3,
		url.Values{"action": {"complete"}, "plan_now": {shownAt}})
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/?view=week&date=2024-01-01" {
		t.Fatalf("completion should keep the selected week: %d %v", response.Code, response.Header())
	}
	data := testSnapshot(t, s)
	if len(data.history) != 1 || data.history[0].Minutes() != 60 || data.tasks[0].Remaining != 40 {
		t.Fatalf("completion should record the whole block: %+v", data)
	}
}

func TestTodayUsesLocalClock(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "demo.db"), true)
	s.now = func() time.Time { return fixtureClock().AddDate(0, 0, 1) }
	h := s.handler()
	response := httptest.NewRecorder()
	h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/?view=today", nil))
	body := response.Body.String()
	if response.Code != http.StatusOK || !strings.Contains(body, "Вторник, 01/12/2026") ||
		!strings.Contains(body, "19:00–20:00 · 60 мин") || strings.Contains(body, "Понедельник, 30/11/2026") {
		t.Fatal("Today should show the day selected by the demo clock")
	}
}

func TestScheduleDateLimits(t *testing.T) {
	now := time.Date(2024, 2, 29, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		date, first, last, previous, next string
	}{
		{"0001-01-01", "0001-01-01", "0001-01-07", "", "/?view=week&date=0001-01-08"},
		{"9999-12-31", "9999-12-27", "9999-12-31", "/?view=week&date=9999-12-20", ""},
		{"2024-02-29", "2024-02-26", "2024-03-03", "/?view=week&date=2024-02-19", "/?view=week&date=2024-03-04"},
		{"0000-12-31", "2024-02-26", "2024-03-03", "/?view=week&date=2024-02-19", "/?view=week&date=2024-03-04"},
	} {
		t.Run(tc.date, func(t *testing.T) {
			view := parseSchedule(url.Values{"view": {"week"}, "date": {tc.date}}).view(now, nil)
			if view.First.Format(calendarDate) != tc.first || view.Last.Format(calendarDate) != tc.last ||
				view.Previous != tc.previous || view.Next != tc.next {
				t.Fatalf("unexpected week bounds and navigation: %+v", view)
			}
		})
	}
}

func TestLocalDayBoundariesAtClockChanges(t *testing.T) {
	for _, tc := range []struct {
		location, date, start string
		hours                 time.Duration
	}{
		{"America/New_York", "2024-03-10", "2024-03-10T00:00:00-05:00", 23},
		{"America/New_York", "2024-11-03", "2024-11-03T00:00:00-04:00", 25},
		{"America/Sao_Paulo", "2018-11-04", "2018-11-04T01:00:00-02:00", 23},
		{"America/Havana", "2024-11-03", "2024-11-03T00:00:00-04:00", 25},
		{"Pacific/Apia", "2011-12-30", "", 0},
	} {
		t.Run(tc.location+"/"+tc.date, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.location)
			if err != nil {
				t.Fatal(err)
			}
			day, err := time.Parse(calendarDate, tc.date)
			if err != nil {
				t.Fatal(err)
			}
			windows := localDayWindows(day, loc)
			if tc.hours == 0 {
				if len(windows) != 0 {
					t.Fatalf("skipped date should have no hours: %v", windows)
				}
				return
			}
			if len(windows) != 1 || windows[0].Start.In(loc).Format(time.RFC3339) != tc.start ||
				windows[0].End.Sub(windows[0].Start) != tc.hours*time.Hour {
				t.Fatalf("unexpected day bounds: %v", windows)
			}
		})
	}
}

func TestScheduleWhenClockReturnsToPreviousDate(t *testing.T) {
	loc, err := time.LoadLocation("America/St_Johns")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2010, 11, 7, 2, 0, 0, 0, time.UTC)
	blocks := []block{{Title: "Across midnight", Start: start, End: start.Add(2 * time.Hour)}}
	view := scheduleSelection{}.view(start.In(loc), blocks)
	if len(view.Days) != 2 || view.Days[0].Date.Day() != 6 || view.Days[1].Date.Day() != 7 {
		t.Fatalf("unexpected dates: %+v", view.Days)
	}
	want := [][]int{{30, 59}, {1, 30}}
	for i, day := range view.Days {
		if len(day.Blocks) != 2 || day.Blocks[0].Minutes() != want[i][0] || day.Blocks[1].Minutes() != want[i][1] {
			t.Fatalf("incorrect grouping for %v: %+v", day.Date, day.Blocks)
		}
		for _, part := range day.Blocks {
			if !part.Original.Start.Equal(blocks[0].Start) || !part.Original.End.Equal(blocks[0].End) {
				t.Fatalf("the pin action must refer to the full block: %+v", part)
			}
		}
	}
	if span := dailySpan(view.Days[1].Blocks[0]); span != "00:00–00:01" {
		t.Fatalf("unexpected span just before the clock returns to Saturday: %s", span)
	}
}
