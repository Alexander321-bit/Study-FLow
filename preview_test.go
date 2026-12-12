package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func expectPreviewResponse(t *testing.T, response *httptest.ResponseRecorder, status int, fragments ...string) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("got status %d, want %d", response.Code, status)
	}
	for _, fragment := range fragments {
		if !strings.Contains(response.Body.String(), fragment) {
			t.Errorf("response is missing %q", fragment)
		}
	}
}

func TestPreviewWindowMatchesSavedPlan(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "preview.db"), true)
	h := s.handler()
	post, _ := pinTestForms(t, &h)
	post(http.StatusSeeOther, url.Values{"action": {"save-weekly"}, "weekday": {"1"},
		"from_date": {"30/11/2026"}, "start_time": {"18:30"}, "end_time": {"19:30"}})
	trial := url.Values{"scenario": {"window"}, "start": {"30/11/2026 19:00"}, "end": {"30/11/2026 19:30"}}
	expectPreviewResponse(t, submitForm(h, "/preview?view=today", 1, trial), http.StatusOK,
		`id="plan-preview" open`, `/preview?view=today#plan-preview`, "Дефицит и просрочка по задачам остались прежними.", "0 → 0 мин")
	trial.Set("end", "30/11/2026 18:59")
	expectPreviewResponse(t, submitForm(h, "/preview", 1, trial), http.StatusBadRequest,
		"Конец интервала должен быть позже начала", `value="30/11/2026 18:59"`)
	trial.Set("end", "30/11/2026 20:00")
	post(http.StatusSeeOther, url.Values{"action": {"save-task"}, "id": {"1"}, "title": {"Подготовить черновик"},
		"deadline": {"01/12/2026 19:00"}, "minutes": {"180"}})
	before := testSnapshot(t, s)
	expectPreviewResponse(t, submitForm(h, "/preview", 1, trial), http.StatusConflict, errStale.Error())
	expectPreviewResponse(t, submitForm(h, "/preview?mode=calendar", 2, trial), http.StatusForbidden)
	expectPreviewResponse(t, submitForm(h, "/preview", 2, trial), http.StatusOK,
		"Общий дефицит до и после · 30 → 0 мин", "Запланировано · 150 → 180 мин", "Дефицит · 30 → 0 мин")
	if after := testSnapshot(t, s); !reflect.DeepEqual(before, after) {
		t.Fatalf("preview changed the stored state: before=%+v after=%+v", before, after)
	}
	post(http.StatusSeeOther, url.Values{"action": {"save-window"}, "start": trial["start"], "end": trial["end"]})
	if saved := testSnapshot(t, s).plan().Outcomes[0]; saved.Missing != 0 || saved.Planned != 180 {
		t.Fatalf("saved plan differs from the preview: %+v", saved)
	}
}

func TestPreviewDeadlineRedistributesShortageAndChecksPins(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "preview.db"), false)
	now := time.Date(2026, 11, 30, 17, 0, 0, 0, time.Local)
	s.now = func() time.Time { return now }
	h := s.handler()
	post, get := pinTestForms(t, &h)
	post(http.StatusSeeOther, url.Values{"action": {"save-window"}, "start": {"30/11/2026 18:00"}, "end": {"30/11/2026 19:00"}})
	post(http.StatusSeeOther, url.Values{"action": {"save-task"}, "title": {"Первая"},
		"deadline": {"30/11/2026 19:00"}, "minutes": {"60"}})
	post(http.StatusSeeOther, url.Values{"action": {"save-task"}, "title": {"Вторая"},
		"deadline": {"30/11/2026 20:00"}, "minutes": {"60"}})
	trial := url.Values{"scenario": {"deadline"}, "task_id": {"1"}, "deadline": {"30/11/2026 21:00"}}
	expectPreviewResponse(t, submitForm(h, "/preview", 3, trial), http.StatusOK,
		"Общий дефицит до и после · 60 → 60 мин", "Дефицит · 0 → 60 мин", "Дефицит · 60 → 0 мин",
		`<option value="1" selected>`, "Дедлайн · 30/11/2026 19:00 → 30/11/2026 21:00")
	trial.Set("deadline", "30/11/2026 17:00")
	expectPreviewResponse(t, submitForm(h, "/preview", 3, trial), http.StatusOK, "Будет просрочена в пробном плане")
	get("Блоки других задач до дедлайна · 60 мин")
	before := testSnapshot(t, s)
	if before.revision != 3 || before.tasks[0].Deadline.Hour() != 19 {
		t.Fatalf("the preview moved the actual deadline: %+v", before.tasks[0])
	}
	post(http.StatusSeeOther, pinForm(now, before.plan().Blocks[0]))
	get("Закреплённые блоки других задач до дедлайна · 60 мин")
	trial.Set("deadline", "30/11/2026 18:59")
	expectPreviewResponse(t, submitForm(h, "/preview", 4, trial), http.StatusBadRequest,
		"Закреплённый блок «Первая»", "блок заканчивается после дедлайна")
	trial.Set("deadline", "30/11/2026 19:00")
	expectPreviewResponse(t, submitForm(h, "/preview", 4, trial), http.StatusOK,
		"Дефицит и просрочка по задачам остались прежними.")
	post(http.StatusSeeOther, url.Values{"action": {"unpin-block"}, "id": {"1"}})
	post(http.StatusSeeOther, url.Values{"action": {"save-task"}, "id": {"1"}, "title": {"Первая"},
		"deadline": {"30/11/2026 21:00"}, "minutes": {"60"}})
	if saved := testSnapshot(t, s).plan().Outcomes; saved[0].ID != 2 || saved[0].Missing != 0 || saved[1].Missing != 60 {
		t.Fatalf("saved deadlines should redistribute the shortage as in preview: %+v", saved)
	}
}

func TestDeficitCountsOnlyFuturePartOfOtherPinnedBlocks(t *testing.T) {
	start := time.Date(2026, 11, 30, 17, 0, 0, 0, time.UTC)
	now := start.Add(30 * time.Minute)
	s := state{
		now:     now,
		windows: []interval{{Start: start, End: start.Add(2 * time.Hour)}},
		pins:    []block{{PinID: 1, TaskID: 1, Start: start, End: start.Add(time.Hour)}},
		tasks: []task{
			{ID: 1, Remaining: 60, Deadline: start.Add(2 * time.Hour)},
			{ID: 2, Remaining: 45, Deadline: start.Add(45 * time.Minute)},
		},
	}
	reason := s.plan().deficitReasons(now)[2]
	if reason.Pinned != 15 || reason.Automatic != 0 || reason.WithoutOtherTasks != 30 {
		t.Fatalf("count only the 15 pinned minutes between now and the second task's deadline: %+v", reason)
	}
}

func TestPreviewAndSaveRejectWindowThatDisplacesPinAfterClockRewind(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "preview.db"), false)
	start := time.Date(2026, 11, 30, 17, 0, 0, 0, time.Local)
	now := start
	s.now = func() time.Time { return now }
	h := s.handler()
	post, _ := pinTestForms(t, &h)
	window := url.Values{"action": {"save-window"}, "start": {"30/11/2026 18:00"}, "end": {"30/11/2026 19:00"}}
	post(http.StatusSeeOther, window)
	post(http.StatusSeeOther, url.Values{"action": {"save-window"}, "start": {"30/11/2026 20:00"}, "end": {"30/11/2026 21:00"}})
	task := url.Values{"action": {"save-task"}, "title": {"Работа"}, "deadline": {"30/11/2026 22:00"}, "minutes": {"120"}}
	post(http.StatusSeeOther, task)
	for _, block := range testSnapshot(t, s).plan().Blocks {
		post(http.StatusSeeOther, pinForm(now, block))
	}
	now = start.Add(2 * time.Hour)
	post(http.StatusSeeOther, url.Values{"action": {"remove-window"}, "id": {"1"}})
	task.Set("id", "1")
	task.Set("minutes", "60")
	post(http.StatusSeeOther, task)
	now = start
	before := testSnapshot(t, s)
	window.Set("scenario", "window")
	const conflict = "у задачи осталось меньше минут, чем закреплено"
	expectPreviewResponse(t, submitForm(h, "/preview", 7, window), http.StatusBadRequest, conflict)
	post(http.StatusBadRequest, window, conflict)
	if after := testSnapshot(t, s); !reflect.DeepEqual(before, after) {
		t.Fatalf("rejecting the proposed window must preserve both pins and the existing window: %+v", after)
	}
}
