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

func TestProgressAfterMissedBlockAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "progress.db")
	s := openTestStore(t, path, false)
	now := time.Date(2026, 12, 1, 16, 50, 0, 0, time.Local)
	clock := func() time.Time { return now }
	s.now = clock
	h := s.handler()

	post := func(revision, want int, values url.Values) {
		t.Helper()
		if got := postForm(h, revision, values); got != want {
			t.Fatalf("%v: got %d, want %d", values, got, want)
		}
	}
	get := func(want ...string) string {
		t.Helper()
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/?view=today", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET: got %d: %s", response.Code, response.Body)
		}
		body := response.Body.String()
		for _, fragment := range want {
			if !strings.Contains(body, fragment) {
				t.Errorf("expected page to contain %q", fragment)
			}
		}
		return body
	}
	post(0, http.StatusSeeOther, url.Values{"action": {"save-task"}, "title": {"Новая задача"},
		"deadline": {"01/12/2026 19:00"}, "minutes": {"90"}})
	post(1, http.StatusSeeOther, url.Values{"action": {"save-window"},
		"start": {"01/12/2026 17:00"}, "end": {"01/12/2026 17:30"}})
	post(2, http.StatusSeeOther, url.Values{"action": {"save-window"},
		"start": {"01/12/2026 18:00"}, "end": {"01/12/2026 19:00"}})
	get("Осталось 90 мин", "Запланировано целиком", "17:00–17:30 · 30 мин", "18:00–19:00 · 60 мин")

	now = now.Add(40 * time.Minute)
	body := get("Осталось 90 мин", "Не хватает 30 мин до дедлайна", "Выполненных блоков пока нет.")
	if strings.Contains(body, "17:00–17:30 · 30 мин") {
		t.Fatal("a missed block should disappear from the current schedule")
	}

	id := strconv.Itoa(testSnapshot(t, s).tasks[0].ID)
	edit := url.Values{"action": {"save-task"}, "id": {id}, "title": {"Новая задача"}, "deadline": {"01/12/2026 19:00"}}
	for _, invalid := range []string{"-1", "1.5", "100001"} {
		edit.Set("minutes", invalid)
		post(3, http.StatusBadRequest, edit)
	}
	edit.Set("minutes", "75")
	post(3, http.StatusSeeOther, edit)
	shownAt := strconv.FormatInt(now.Unix(), 10)
	get("Осталось 75 мин", "Не хватает 15 мин до дедлайна", `name="plan_now" value="`+shownAt+`"`)

	now = now.Add(90 * time.Minute)
	get("Просрочено · Осталось 75 мин", "На сегодня блоков нет.", "Выполненных блоков пока нет.")
	complete := url.Values{"action": {"complete"}, "plan_now": {shownAt}}
	post(4, http.StatusSeeOther, complete)
	post(4, http.StatusConflict, complete)
	get("Просрочено · Осталось 15 мин", "01/12/2026 18:00–19:00 · 60 мин")
	post(5, http.StatusBadRequest, url.Values{"action": {"complete"}, "plan_now": {strconv.FormatInt(now.Unix(), 10)}})

	edit.Set("deadline", "01/12/2026 20:00")
	edit.Set("minutes", "15")
	post(5, http.StatusSeeOther, edit)
	post(6, http.StatusSeeOther, url.Values{"action": {"save-window"},
		"start": {"01/12/2026 19:30"}, "end": {"01/12/2026 20:00"}})
	get("19:30–19:45 · 15 мин", "01/12/2026 18:00–19:00 · 60 мин")
	edit.Set("minutes", "0")
	post(7, http.StatusSeeOther, edit)
	body = get("<h3>Завершённые задачи</h3>", "<li><strong>Новая задача</strong></li>",
		"Активных задач пока нет.", "На сегодня блоков нет.")
	if strings.Contains(body, "19:30–19:45") {
		t.Fatal("closing a task should release its future block immediately")
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, path, false)
	now = now.Add(time.Hour)
	s.now = clock
	h = s.handler()
	body = get("<h3>Завершённые задачи</h3>", "<li><strong>Новая задача</strong></li>",
		"Активных задач пока нет.", "На сегодня блоков нет.", "01/12/2026 18:00–19:00 · 60 мин")
	_, active, found := strings.Cut(body, "<h2>Задачи</h2>")
	if !found || strings.Contains(active, "Новая задача") || strings.Contains(body, "Просрочено") ||
		strings.Contains(body, "Выполнить ближайший блок") {
		t.Fatal("a manually closed task should only appear in history after restart")
	}
	data := testSnapshot(t, s)
	if data.revision != 8 || len(data.history) != 1 || data.history[0].Minutes() != 60 || data.tasks[0].Remaining != 0 {
		t.Fatalf("unexpected state after closing and reopening the database: %+v", data)
	}
}

func TestPlanAllocatesOnlyWholeMinutes(t *testing.T) {
	now := time.Date(2026, 11, 30, 18, 0, 0, 0, time.UTC)
	at := func(seconds int) time.Time { return now.Add(time.Duration(seconds) * time.Second) }
	tasks := []task{
		{ID: 1, Deadline: at(105), Remaining: 1},
		{ID: 2, Deadline: at(120), Remaining: 1},
		{ID: 3, Deadline: at(300), Remaining: 2},
	}
	windows := []interval{
		{Start: now, End: at(30)},
		{Start: at(60), End: at(200)},
	}
	result := buildPlan(now, tasks, windows)
	if len(result.Blocks) != 2 {
		t.Fatalf("expected two whole-minute blocks, got %v", result.Blocks)
	}
	first, second := result.Blocks[0], result.Blocks[1]
	if first.TaskID != 2 || !first.Start.Equal(at(60)) || !first.End.Equal(at(120)) ||
		second.TaskID != 3 || !second.Start.Equal(at(120)) || !second.End.Equal(at(180)) {
		t.Fatalf("short fragments should not consume usable time: %v", result.Blocks)
	}
	for i, want := range []int{1, 0, 1} {
		if got := result.Outcomes[i].Missing; got != want {
			t.Errorf("task %d: missing %d min, want %d", tasks[i].ID, got, want)
		}
	}
}

func BenchmarkWeeklyPlan50Tasks(b *testing.B) {
	now := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	s := state{now: now}
	for day := 0; day < 7; day++ {
		date := now.AddDate(0, 0, day)
		s.windows = append(s.windows,
			interval{Start: date.Add(time.Hour), End: date.Add(3 * time.Hour)},
			interval{Start: date.Add(2 * time.Hour), End: date.Add(5 * time.Hour)},
			interval{Start: date.Add(6 * time.Hour), End: date.Add(10 * time.Hour)})
		s.history = append(s.history, block{Start: date.Add(time.Hour), End: date.Add(90 * time.Minute)})
	}
	for i := 0; i < 50; i++ {
		s.tasks = append(s.tasks, task{ID: i + 1, Title: "Задача",
			Deadline:  now.AddDate(0, 0, i%7).Add(4*time.Hour + time.Duration(i%8)*time.Hour),
			Remaining: 15 + i*17%140})
	}
	var p plan
	var view scheduleView
	selection := scheduleSelection{}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		p = s.plan()
		view = selection.view(now, p.Blocks)
	}
	b.StopTimer()
	daysWithBlocks := 0
	for _, day := range view.Days {
		if len(day.Blocks) != 0 {
			daysWithBlocks++
		}
	}
	if len(p.Outcomes) != 50 || daysWithBlocks != 7 {
		b.Fatalf("benchmark must plan 50 tasks across seven days: %d outcomes, %d days with blocks", len(p.Outcomes), daysWithBlocks)
	}
}
