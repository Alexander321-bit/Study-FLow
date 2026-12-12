package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestWeeklyReportReadsFullHistoryAcrossWeeks(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "report.db"), false)
	local := func(day, hour, minute int) time.Time {
		return time.Date(2027, 1, day, hour, minute, 0, 0, time.Local)
	}
	s.now = func() time.Time { return local(6, 12, 0) }
	h := s.handler()
	post, _ := pinTestForms(t, &h)
	post(http.StatusSeeOther, url.Values{"action": {"save-task"}, "title": {"Последнее название"},
		"deadline": {"07/01/2027 19:00"}, "minutes": {"60"}})
	post(http.StatusSeeOther, url.Values{"action": {"save-task"}, "title": {"Удалённая задача"},
		"deadline": {"07/01/2027 19:00"}, "minutes": {"60"}})
	post(http.StatusSeeOther, url.Values{"action": {"save-task"}, "title": {"Только по плану"},
		"deadline": {"07/01/2027 20:00"}, "minutes": {"60"}})
	post(http.StatusSeeOther, url.Values{"action": {"save-window"}, "start": {"07/01/2027 18:00"}, "end": {"07/01/2027 20:00"}})
	record := func(id int, title string, start, end time.Time) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO history (task_id, title, start_at, end_at) VALUES (?, ?, ?, ?)`,
			id, title, start.Unix(), end.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 6; i++ {
		start := local(4, 10, i*10)
		record(1, "Прежнее название", start, start.Add(10*time.Minute))
	}
	record(1, "Последнее название", local(5, 23, 50), local(6, 0, 10))
	record(2, "Удалённая задача", local(3, 23, 30), local(4, 0, 30))
	record(4, "Блок до границы", local(3, 22, 0), local(3, 23, 0))
	record(4, "Последний блок недели", local(3, 23, 0), local(3, 23, 30))
	record(5, "Блок до полуночи", local(10, 23, 50), local(11, 0, 0))
	record(4, "Блок после границы", local(11, 0, 0), local(11, 1, 0))
	post(http.StatusSeeOther, url.Values{"action": {"remove-task"}, "id": {"2"}})
	before := testSnapshot(t, s)
	if len(before.history) != 12 || len(before.recentBlocks) != 5 {
		t.Fatalf("test requires more records than the recent history list: %+v", before)
	}
	get := func(path string, status int, want ...string) string {
		t.Helper()
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != status || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("GET %s returned %d and %v", path, response.Code, response.Header())
		}
		html := response.Body.String()
		for _, fragment := range want {
			if !strings.Contains(html, fragment) {
				t.Errorf("GET %s is missing %q", path, fragment)
			}
		}
		return html
	}
	current := get("/report", http.StatusOK, `<a href="/report" aria-current="page">Отчёт</a>`,
		"04/01/2027 — 10/01/2027", `<dd>120 мин</dd>`, `<dd>8</dd>`,
		`<strong>Последнее название</strong><span class="time">80 мин</span>`,
		`<strong>Удалённая задача</strong><span class="time">30 мин</span>`,
		`Понедельник, 04/01/2027</time><span class="time">90 мин</span>`,
		`Вторник, 05/01/2027</time><span class="time">10 мин</span>`,
		`Среда, 06/01/2027</time><span class="time">10 мин</span>`,
		`Воскресенье, 10/01/2027</time><span class="time">10 мин</span>`,
		`/report?date=2026-12-28`, `/report?date=2027-01-11`)
	for _, excluded := range []string{"Только по плану", "Прежнее название", "Блок до границы", "Блок после границы"} {
		if strings.Contains(current, excluded) {
			t.Errorf("unexpected entry %q in current report", excluded)
		}
	}
	get("/report?date=03%2F01%2F2027", http.StatusOK, "28/12/2026 — 03/01/2027",
		`<dd>120 мин</dd>`, `<dd>3</dd>`, "Удалённая задача", "Последний блок недели", `value="03/01/2027"`)
	get("/report?date=2027-01-11", http.StatusOK, `<dd>60 мин</dd>`, `<dd>1</dd>`, "Блок после границы")
	get("/report?date=2027-01-18", http.StatusOK, `<dd>0 мин</dd>`, "За эту неделю выполненной работы пока нет.")
	get("/report?date=31%2F02%2F2027", http.StatusBadRequest, "Выбери корректную дату")
	get("/report?date=0001-01-01", http.StatusOK, "01/01/0001 — 07/01/0001")
	get("/report?date=9999-12-31", http.StatusOK, "27/12/9999 — 31/12/9999")
	if after := testSnapshot(t, s); !reflect.DeepEqual(before, after) {
		t.Fatalf("viewing reports must preserve stored data: before=%+v after=%+v", before, after)
	}
}

func TestWeeklyReportUsesLocalClockAndRecordedIntervals(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "demo.db"), true)
	h := s.handler()
	post, _ := pinTestForms(t, &h)
	post(http.StatusSeeOther, fixtureCompletion())
	s.now = func() time.Time { return fixtureClock().AddDate(0, 0, 7) }
	ctx := context.Background()
	current, err := s.weeklyReport(ctx, nil)
	if err != nil || current.First.Format(dateOnly) != "07/12/2026" || current.Minutes != 0 {
		t.Fatalf("the default period should follow the local clock: %+v, %v", current, err)
	}
	lastWeek := current.First.AddDate(0, 0, -7)
	previous, err := s.weeklyReport(ctx, &lastWeek)
	if err != nil || previous.Minutes != 60 || previous.StartedBlocks != 1 || previous.Days[0].Minutes != 60 {
		t.Fatalf("the completed block should stay in its original week: %+v, %v", previous, err)
	}
}

func TestReportSplitsBlockWhenClockReturnsToPreviousDay(t *testing.T) {
	loc, err := time.LoadLocation("America/St_Johns")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2010, 11, 7, 2, 0, 0, 0, time.UTC)
	report := newWeeklyReport(start.In(loc), nil)
	report.summarize([]block{{TaskID: 1, Title: "Работа", Start: start, End: start.Add(2 * time.Hour)}})
	if report.Minutes != 120 || report.StartedBlocks != 1 || report.Days[5].Minutes != 89 || report.Days[6].Minutes != 31 {
		t.Fatalf("the time spans two disjoint pieces of each date: %+v", report)
	}
}
