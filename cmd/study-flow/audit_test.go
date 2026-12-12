package main

import (
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRejectedFormPreservesDraftAndStoredValues(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "draft.db"), true)
	h := s.handler()
	edit := url.Values{"action": {"save-task"}, "id": {"1"}, "title": {"Черновик исправления"},
		"deadline": {"31/11/2026 20:00"}, "minutes": {"45"}}
	expectPreviewResponse(t, submitForm(h, "/change", 0, edit), http.StatusBadRequest,
		"<details open>\n<summary>Изменить задачу", `value="Черновик исправления"`, `value="31/11/2026 20:00"`)
	window := url.Values{"action": {"save-window"}, "start": {"30/11/2026 21:00"}, "end": {"30/11/2026 20:00"}}
	expectPreviewResponse(t, submitForm(h, "/change", 0, window), http.StatusBadRequest,
		"<details class=\"edit\" open>\n<summary>Добавить интервал", `value="30/11/2026 21:00"`)
	window.Set("id", "3")
	expectPreviewResponse(t, submitForm(h, "/change", 0, window), http.StatusBadRequest, `value="30/11/2026 21:00"`)
	response := submitForm(h, "/change?mode=calendar", 0, url.Values{"action": {"remove-task"}, "id": {"999"}})
	expectPreviewResponse(t, response, http.StatusBadRequest, "Задача не найдена")
	if strings.Contains(response.Body.String(), `<dialog open id="calendar-editor"`) {
		t.Fatal("failed deletion opened an unrelated editor with empty task fields")
	}
	saved := testSnapshot(t, s)
	if saved.revision != 0 || saved.tasks[0].Title != "Подготовить черновик" ||
		saved.windows[0].Start.Hour() != 18 || len(saved.windows) != 2 {
		t.Fatalf("rejected forms changed stored values: %+v", saved)
	}
}

func TestMovedWindowVisitsDateBetweenClockRollbackEndpoints(t *testing.T) {
	loc, err := time.LoadLocation("America/St_Johns")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2010, 11, 7, 2, 0, 0, 0, time.UTC).In(loc)
	end := start.Add(time.Hour)
	if start.Day() != 6 || end.Day() != 6 {
		t.Fatalf("expected two Saturday endpoints, got %v and %v", start, end)
	}
	key := occurrenceKey{RuleID: 1, Date: "2010-11-06"}
	s := state{now: start, weeklyExceptions: map[occurrenceKey]weeklyException{
		key: {occurrenceKey: key, Window: interval{Start: start, End: end}},
	}}
	sunday := civilDay(start).AddDate(0, 0, 1)
	found := s.occurrences(sunday, sunday.AddDate(0, 0, 1))
	if len(found) != 1 || found[0].occurrenceKey != key {
		t.Fatalf("the window should be visible in the short Sunday interval: %+v", found)
	}
	pin := block{Start: start.Add(30 * time.Minute), End: end}
	if pin.Start.Day() != 7 || !s.pinFitsAvailability(pin) {
		t.Fatalf("a valid pin can start on Sunday and end after the clock returns to Saturday: %+v", pin)
	}
}

func TestScheduleKeepsWholeMinuteAcrossSubminuteDayBoundary(t *testing.T) {
	start := time.Date(2027, 1, 5, 23, 59, 30, 0, time.UTC)
	b := block{Start: start, End: start.Add(time.Minute)}
	view := scheduleSelection{}.view(start, []block{b})
	if len(view.Days) != 2 || view.Days[0].Blocks[0].Minutes() != 0 || view.Days[1].Blocks[0].Minutes() != 1 {
		t.Fatalf("minute count changed after splitting the block: %+v", view.Days)
	}
	if got := dailySpan(view.Days[1].Blocks[0]); got != "00:00:00–00:00:30" {
		t.Fatalf("the second part must show its actual duration: %s", got)
	}
}

func TestHistorySubtractionKeepsGapsAcrossUnorderedWindows(t *testing.T) {
	now := time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return now.Add(time.Duration(minutes) * time.Minute) }
	windows := []interval{{Start: at(50), End: at(70)}, {Start: at(0), End: at(20)}, {Start: at(10), End: at(25)}}
	history := []block{{Start: at(5), End: at(10)}, {Start: at(15), End: at(55)}, {Start: at(60), End: at(62)}}
	free := unworkedWindows(windows, history)
	want := [][2]int{{0, 5}, {10, 15}, {55, 60}, {62, 70}}
	if len(free) != len(want) {
		t.Fatalf("wrong number of gaps: %+v", free)
	}
	for i, bounds := range want {
		if !free[i].Start.Equal(at(bounds[0])) || !free[i].End.Equal(at(bounds[1])) {
			t.Fatalf("gap %d has wrong bounds: %+v", i, free[i])
		}
	}
}

func TestLocalTimeWindowsKeepTransitionsBeyondExtrapolatedLeapYear(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2040, 12, 30, 0, 0, 0, 0, time.UTC)
	until := time.Date(2041, 7, 1, 0, 0, 0, 0, time.UTC)
	windows := mergeWindows(localTimeWindows(from, until, loc))
	wantEnd := time.Date(2041, 7, 1, 0, 0, 0, 0, loc)
	if len(windows) != 1 || !windows[0].End.Equal(wantEnd) {
		t.Fatalf("the interval must use summer time at the end: %+v", windows)
	}
}
