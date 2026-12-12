package main

import (
	"context"
	"database/sql"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestControlScenario(t *testing.T) {
	path := filepath.Join(t.TempDir(), "demo.db")
	s := openTestStore(t, path, true)
	h := s.handler()
	get := func(want ...string) string {
		t.Helper()
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET /: got %d: %s", response.Code, response.Body)
		}
		for _, fragment := range want {
			if !strings.Contains(response.Body.String(), fragment) {
				t.Errorf("expected page to contain %q", fragment)
			}
		}
		return response.Body.String()
	}
	post := func(revision int, status int, values url.Values) {
		t.Helper()
		if got := postForm(h, revision, values); got != status {
			t.Fatalf("%v: got %d, want %d", values, got, status)
		}
	}
	get("Не хватает 30 мин до дедлайна", "Понедельник, 30/11/2026", "Вторник, 01/12/2026", "18:00–19:00 · 60 мин", "19:00–20:00 · 60 мин")
	post(0, http.StatusSeeOther, fixtureCompletion())
	post(0, http.StatusConflict, fixtureCompletion())
	post(1, http.StatusBadRequest, url.Values{
		"action": {"save-window"}, "id": {"4"},
		"start": {"01/12/2026 20:00"}, "end": {"01/12/2026 18:30"},
	})
	post(1, http.StatusSeeOther, url.Values{
		"action": {"save-window"}, "id": {"4"},
		"start": {"01/12/2026 18:30"}, "end": {"01/12/2026 20:00"},
	})
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, path, false)
	s.now = fixtureClock
	h = s.handler()
	get("Не хватает 60 мин до дедлайна", "18:30–19:00 · 30 мин", "19:00–20:00 · 60 мин", "30/11/2026 18:00–19:00")
	state := testSnapshot(t, s)
	if len(state.history) != 1 || state.history[0].Minutes() != 60 || state.tasks[0].Remaining != 90 {
		t.Fatalf("unexpected progress: %v, %v", state.history, state.tasks)
	}
	s.now = func() time.Time { return time.Date(2026, 12, 1, 19, 0, 0, 0, time.Local) }
	get("Просрочено · Осталось 90 мин", "01/12/2026 19:00–20:00")
	s.now = fixtureClock
	if plan := testSnapshot(t, s).plan(); len(plan.Blocks) != 2 || plan.Blocks[0].Start.Format(dateInput) != "01/12/2026 18:30" {
		t.Fatalf("completed time must stay occupied after rewinding the system clock: %+v", plan)
	}
	post(2, http.StatusSeeOther, fixtureCompletion())
	get("Осталось 60 мин")
	post(3, http.StatusSeeOther, fixtureCompletion())
	body := get("<h3>Завершённые задачи</h3>", "<li><strong>Решить тренировочные задачи</strong></li>",
		"01/12/2026 19:00–20:00 · 60 мин", "Осталось 60 мин")
	_, active, found := strings.Cut(body, "<h2>Задачи</h2>")
	if !found || strings.Contains(active, "Решить тренировочные задачи") {
		t.Fatal("a task completed by its final block should only appear in history")
	}
}

func postForm(h http.Handler, revision int, values url.Values) int {
	return submitForm(h, "/change", revision, values).Code
}

func submitForm(h http.Handler, path string, revision int, values url.Values) *httptest.ResponseRecorder {
	values.Set("revision", strconv.Itoa(revision))
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	h.ServeHTTP(response, request)
	return response
}

func TestLegacyDemoDatabaseIsRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	s := openTestStore(t, path, true)
	if _, err := s.db.Exec("UPDATE settings SET demo = 1 WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	reopened, err := openStore(context.Background(), path)
	if reopened != nil {
		reopened.db.Close()
	}
	if !errors.Is(err, errWrongDB) {
		t.Fatalf("legacy demo database open returned %v", err)
	}
	if saved := testSnapshot(t, s); len(saved.tasks) != 2 || saved.revision != 0 {
		t.Fatalf("opening the legacy file changed its contents: %+v", saved)
	}
}

func TestPersonalDataSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "личный план #1.db")
	s := openTestStore(t, path, false)
	h := s.handler()
	now := time.Date(2026, time.November, 30, 17, 0, 42, 0, time.Local)
	clock := func() time.Time { return now }
	s.now = clock

	initial := testSnapshot(t, s)
	if len(initial.tasks) != 0 || len(initial.windows) != 0 || len(initial.history) != 0 {
		t.Fatalf("expected an empty personal database: %+v", initial)
	}
	get := func() string {
		t.Helper()
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET /: got %d: %s", response.Code, response.Body)
		}
		return response.Body.String()
	}
	post := func(revision, want int, values url.Values) {
		t.Helper()
		if got := postForm(h, revision, values); got != want {
			t.Fatalf("%v: got %d, want %d", values, got, want)
		}
	}
	body := get()
	for _, control := range []string{"Сбросить пример", "Перевести часы"} {
		if strings.Contains(body, control) {
			t.Fatalf("personal page shows a demo control: %s", control)
		}
	}
	if !strings.Contains(html.UnescapeString(body), "30/11/2026 17:00 (UTC"+now.Format("-07:00")+")") {
		t.Fatal("personal page should show the local calculation time and UTC offset")
	}
	post(0, http.StatusBadRequest, url.Values{"action": {"clock"}, "now": {"01/12/2026 01:00"}})
	for revision, values := range []url.Values{
		{"action": {"save-task"}, "title": {"Своя задача"}, "deadline": {"30/11/2026 20:00"}, "minutes": {"90"}, "category": {" Математика "}},
		{"action": {"save-window"}, "start": {"30/11/2026 18:00"}, "end": {"30/11/2026 19:00"}},
		{"action": {"save-window"}, "start": {"30/11/2026 19:30"}, "end": {"30/11/2026 20:00"}},
		{"action": {"save-task"}, "title": {"Следующая задача"}, "deadline": {"30/11/2026 21:00"}, "minutes": {"60"}},
	} {
		post(revision, http.StatusSeeOther, values)
	}
	shownAt := strconv.FormatInt(now.Truncate(time.Minute).Unix(), 10)
	body = get()
	for _, fragment := range []string{"<small>Математика</small>", `name="plan_now" value="` + shownAt + `"`,
		`value="remove-task"`, "30/11/2026 18:00–19:00"} {
		if !strings.Contains(body, fragment) {
			t.Fatalf("expected the personal page to contain %q", fragment)
		}
	}
	future := strconv.FormatInt(now.Truncate(time.Minute).Add(time.Minute).Unix(), 10)
	post(4, http.StatusConflict, url.Values{"action": {"complete"}, "plan_now": {future}})
	post(4, http.StatusConflict, url.Values{"action": {"complete"}})
	now = now.Add(125 * time.Minute)
	if body := get(); !strings.Contains(body, "30/11/2026 19:05") || strings.Contains(body, "30/11/2026 18:00–19:00") {
		t.Fatal("a fresh personal page should plan from the new minute")
	}
	post(4, http.StatusSeeOther, url.Values{"action": {"complete"}, "plan_now": {shownAt}})

	beforeEdit := testSnapshot(t, s)
	taskID := strconv.Itoa(beforeEdit.tasks[0].ID)
	edit := url.Values{"action": {"save-task"}, "id": {taskID}, "title": {"Задача после правки"},
		"deadline": {"30/11/2026 20:00"}, "minutes": {"30"}, "category": {strings.Repeat("Я", 81)}}
	post(5, http.StatusBadRequest, edit)
	edit.Set("category", "Экзамен")
	post(5, http.StatusSeeOther, edit)

	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, path, false)
	s.now = clock
	h = s.handler()
	post(4, http.StatusConflict, url.Values{"action": {"complete"}, "plan_now": {shownAt}})
	post(6, http.StatusBadRequest, url.Values{"action": {"reset"}})
	data := testSnapshot(t, s)
	if data.revision != 6 || data.now.Format(dateInput) != "30/11/2026 19:05" ||
		len(data.tasks) != 2 || data.tasks[0].Category != "Экзамен" || data.tasks[0].Remaining != 30 ||
		len(data.windows) != 2 || data.windows[0].Start.Format(dateInput) != "30/11/2026 18:00" ||
		len(data.history) != 1 || data.history[0].Title != "Своя задача" || data.history[0].Minutes() != 60 {
		t.Fatalf("unexpected state after restart: %+v", data)
	}
	post(6, http.StatusSeeOther, url.Values{"action": {"remove-task"}, "id": {taskID}})
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, path, false)
	s.now = clock
	data = testSnapshot(t, s)
	blocks := data.plan().Blocks
	if data.revision != 7 || len(data.tasks) != 1 || len(data.history) != 1 || data.history[0].Title != "Своя задача" ||
		len(blocks) != 1 || blocks[0].Title != "Следующая задача" || blocks[0].Start.Format(dateInput) != "30/11/2026 19:30" {
		t.Fatalf("deleting the task should preserve history and free its planned time: %+v, %v", data, blocks)
	}
}

func TestMigratesExistingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	legacy, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	if _, err := legacy.Exec(schemaV0 + `
		INSERT INTO settings (id, demo, now, revision) VALUES (1, 0, 60, 8);
		INSERT INTO tasks (id, title, deadline, remaining) VALUES (5, 'Существующая задача', 3600, 20);
		INSERT INTO tasks (id, title, deadline, remaining) VALUES
			(6, 'Старая завершённая задача', 7200, 0), (7, 'Недавно добавленная задача', 1800, 0);
		INSERT INTO availability (id, start_at, end_at) VALUES (9, 0, 1800);
		INSERT INTO history (task_id, title, start_at, end_at) VALUES (5, 'Существующая задача', 0, 600);
	`); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	s := openTestStore(t, path, false)
	data := testSnapshot(t, s)
	if data.revision != 8 || len(data.tasks) != 3 || data.tasks[0].ID != 5 ||
		data.tasks[0].Remaining != 20 || data.tasks[0].Category != "" || data.tasks[0].Deadline.Unix() != 3600 ||
		len(data.windows) != 1 || data.windows[0].ID != 9 || data.windows[0].End.Unix() != 1800 ||
		len(data.history) != 1 || data.history[0].TaskID != 5 || data.history[0].Minutes() != 10 {
		t.Fatalf("migration changed existing data: %+v", data)
	}
	if len(data.recentTasks) != 2 || data.recentTasks[0].ID != 7 || data.recentTasks[1].ID != 6 {
		t.Fatalf("legacy tasks should fall back to creation order: %v", data.recentTasks)
	}
	if err := s.apply(context.Background(), 8, change{action: "save-task", task: task{
		ID: 5, Title: data.tasks[0].Title, Deadline: data.tasks[0].Deadline,
	}}); err != nil {
		t.Fatal(err)
	}
	data = testSnapshot(t, s)
	if len(data.recentTasks) != 3 || data.recentTasks[0].ID != 5 || data.recentTasks[1].ID != 7 {
		t.Fatalf("the newly closed task should come first: %v", data.recentTasks)
	}
}

func TestConcurrentCompletionUsesRevisionOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "demo.db")
	first := openTestStore(t, path, true)
	second := openTestStore(t, path, false)
	second.now = fixtureClock
	statuses := make(chan int, 2)
	for _, s := range []*store{first, second} {
		go func(h http.Handler) {
			statuses <- postForm(h, 0, fixtureCompletion())
		}(s.handler())
	}
	a, b := <-statuses, <-statuses
	if a == b || (a != http.StatusSeeOther && b != http.StatusSeeOther) ||
		(a != http.StatusConflict && b != http.StatusConflict) {
		t.Fatalf("expected one success and one conflict, got %d and %d", a, b)
	}
	data := testSnapshot(t, second)
	if data.revision != 1 || len(data.history) != 1 || data.tasks[0].Remaining != 90 {
		t.Fatalf("block should be counted once: %+v", data)
	}
}

func TestCompletionRollsBackWhenHistoryWriteFails(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "demo.db"), true)
	if _, err := s.db.Exec(
		`CREATE TRIGGER reject_history BEFORE INSERT ON history BEGIN SELECT RAISE(ABORT, 'test failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.apply(context.Background(), 0, change{action: "complete", now: fixtureClock()}); err == nil {
		t.Fatal("expected completion to fail")
	}
	data := testSnapshot(t, s)
	if data.revision != 0 || len(data.history) != 0 || data.tasks[0].Remaining != 150 ||
		data.now.Format(dateInput) != "30/11/2026 17:00" {
		t.Fatalf("failed completion changed state: %+v", data)
	}
}

func openTestStore(t *testing.T, path string, seed bool) *store {
	t.Helper()
	s, err := openStore(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	if seed {
		s.now = fixtureClock
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := loadExample(context.Background(), tx); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func testSnapshot(t *testing.T, s *store) state {
	t.Helper()
	data, err := s.snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestOverlapAndEqualDeadlines(t *testing.T) {
	now := time.Date(2026, 11, 30, 18, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return now.Add(time.Duration(minutes) * time.Minute) }
	tasks := []task{
		{ID: 1, Title: "First", Deadline: at(60), Remaining: 40},
		{ID: 2, Title: "Second", Deadline: at(60), Remaining: 30},
		{ID: 3, Title: "Overdue", Deadline: now, Remaining: 10},
		{ID: 4, Title: "Complete", Deadline: at(45)},
	}
	windows := []interval{{1, at(15), at(60)}, {2, at(-15), at(30)}}
	result := buildPlan(now, tasks, windows)
	if len(result.Blocks) != 2 {
		t.Fatalf("unexpected blocks: %v", result.Blocks)
	}
	first, second := result.Blocks[0], result.Blocks[1]
	if first.TaskID != 1 || !first.Start.Equal(now) || !first.End.Equal(at(40)) ||
		second.TaskID != 2 || !second.Start.Equal(at(40)) || !second.End.Equal(at(60)) {
		t.Errorf("unexpected placement: %v", result.Blocks)
	}
	if !result.Outcomes[0].Overdue || result.Outcomes[0].Missing != 10 ||
		result.Outcomes[2].Missing != 0 || result.Outcomes[3].Missing != 10 {
		t.Errorf("unexpected outcomes: %v", result.Outcomes)
	}
}

func fixtureClock() time.Time {
	return time.Date(2026, 11, 30, 17, 0, 0, 0, time.Local)
}

func fixtureCompletion() url.Values {
	return url.Values{"action": {"complete"}, "plan_now": {strconv.FormatInt(fixtureClock().Unix(), 10)}}
}
func loadExample(ctx context.Context, tx *sql.Tx) error {
	at := func(day, hour int) int64 {
		return time.Date(2026, time.November, 30+day, hour, 0, 0, 0, time.Local).Unix()
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tasks (id, title, deadline, remaining)
		VALUES (1, 'Подготовить черновик', ?, 150), (2, 'Решить тренировочные задачи', ?, 60)`,
		at(1, 19), at(2, 12)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO availability (id, start_at, end_at)
		VALUES (3, ?, ?), (4, ?, ?)`, at(0, 18), at(0, 19), at(1, 18), at(1, 20)); err != nil {
		return err
	}
	return nil
}
