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

func pinForm(now time.Time, block block) url.Values {
	return url.Values{
		"action": {"pin-block"}, "task_id": {strconv.Itoa(block.TaskID)},
		"plan_now":    {strconv.FormatInt(now.Unix(), 10)},
		"block_start": {strconv.FormatInt(block.Start.Unix(), 10)},
		"block_end":   {strconv.FormatInt(block.End.Unix(), 10)},
	}
}

func pinTestForms(t *testing.T, h *http.Handler) (post func(int, url.Values, ...string), get func(...string)) {
	t.Helper()
	check := func(response *httptest.ResponseRecorder, status int, want []string) {
		t.Helper()
		if response.Code != status {
			t.Fatalf("got status %d, want %d", response.Code, status)
		}
		for _, fragment := range want {
			if !strings.Contains(response.Body.String(), fragment) {
				t.Errorf("missing %q", fragment)
			}
		}
	}
	revision := 0
	return func(status int, values url.Values, want ...string) {
			t.Helper()
			check(submitForm(*h, "/change", revision, values), status, want)
			if status == http.StatusSeeOther {
				revision++
			}
		}, func(want ...string) {
			t.Helper()
			response := httptest.NewRecorder()
			(*h).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
			check(response, http.StatusOK, want)
		}
}

func TestPinnedBlockSurvivesReplanningAndCompletesOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pins.db")
	s := openTestStore(t, path, false)
	now := time.Date(2026, 11, 30, 17, 0, 0, 0, time.Local)
	clock := func() time.Time { return now }
	s.now = clock
	h := s.handler()
	post, get := pinTestForms(t, &h)

	window := url.Values{"action": {"save-window"}, "start": {"30/11/2026 18:00"}, "end": {"30/11/2026 20:00"}}
	post(http.StatusSeeOther, window)
	task := url.Values{"action": {"save-task"}, "title": {"Дальняя задача"},
		"deadline": {"02/12/2026 09:00"}, "minutes": {"60"}}
	post(http.StatusSeeOther, task)
	data := testSnapshot(t, s)
	before := data.plan().Blocks[0]
	get("18:00–19:00 · 60 мин", `value="pin-block"`,
		`name="block_start" value="`+strconv.FormatInt(before.Start.Unix(), 10)+`"`)
	forged := pinForm(now, before)
	forged.Set("block_end", strconv.FormatInt(before.End.Add(time.Minute).Unix(), 10))
	post(http.StatusBadRequest, forged, "Этот блок уже изменился")
	post(http.StatusSeeOther, pinForm(now, before))
	post(http.StatusBadRequest, pinForm(now, before), "Этот блок уже изменился")
	post(http.StatusSeeOther, url.Values{"action": {"save-task"}, "title": {"Срочная задача"},
		"deadline": {"30/11/2026 20:00"}, "minutes": {"120"}})

	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, path, false)
	s.now = clock
	h = s.handler()
	get("Закреплён", "Снять закрепление", "19:00–20:00 · 60 мин", "Не хватает 60 мин до дедлайна")
	data = testSnapshot(t, s)
	result := data.plan()
	if len(result.Blocks) != 2 || result.Blocks[0].PinID == 0 || !result.Blocks[0].Start.Equal(before.Start) ||
		result.Outcomes[0].Missing != 60 || result.Outcomes[1].Planned != 60 || result.Outcomes[1].Remaining != 60 {
		t.Fatalf("the earlier deadline must plan around the saved pin: %+v", result)
	}

	window.Set("id", strconv.Itoa(data.windows[0].ID))
	window.Set("start", "30/11/2026 18:30")
	post(http.StatusBadRequest, window, "Закреплённый блок «Дальняя задача»", "границы свободного времени")
	task.Set("id", strconv.Itoa(before.TaskID))
	task.Set("deadline", "30/11/2026 18:59")
	post(http.StatusBadRequest, task, "после дедлайна")
	task.Set("deadline", "02/12/2026 09:00")
	task.Set("minutes", "59")
	post(http.StatusBadRequest, task, "осталось меньше минут")
	if snapshot := testSnapshot(t, s); snapshot.revision != 4 ||
		snapshot.tasks[0].Remaining != 60 || snapshot.windows[0].Start.Format(dateInput) != "30/11/2026 18:00" {
		t.Fatalf("conflicting changes must roll back: %+v", snapshot)
	}

	// An overlapping window can replace the source window without losing the pin.
	replacement := url.Values{"action": {"save-window"}, "start": {"30/11/2026 18:00"}, "end": {"30/11/2026 20:00"}}
	post(http.StatusSeeOther, replacement)
	post(http.StatusSeeOther, url.Values{"action": {"remove-window"}, "id": {window.Get("id")}})

	now = before.Start.Add(20 * time.Minute)
	get("18:00–19:00 · 60 мин", "Закреплён")
	finish := url.Values{"action": {"complete"}, "plan_now": {strconv.FormatInt(now.Unix(), 10)}}
	post(http.StatusSeeOther, finish)
	if got := postForm(h, 6, finish); got != http.StatusConflict {
		t.Fatalf("replayed completion: got %d", got)
	}
	data = testSnapshot(t, s)
	if len(data.pins) != 0 || len(data.history) != 1 || data.history[0].Minutes() != 60 ||
		data.tasks[0].Remaining != 0 || data.tasks[1].Remaining != 120 {
		t.Fatalf("completion should remove the pin and record the block once: %+v", data)
	}
}

func TestMissedRecurringPinDoesNotConsumeWork(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "pins-weekly.db"), false)
	now := time.Date(2026, 12, 1, 17, 0, 0, 0, time.Local)
	s.now = func() time.Time { return now }
	h := s.handler()
	post, get := pinTestForms(t, &h)

	post(http.StatusSeeOther, url.Values{"action": {"save-weekly"}, "weekday": {"2", "8"},
		"from_date": {"01/12/2026"}, "start_time": {"18:00"}, "end_time": {"19:00"}})
	post(http.StatusSeeOther, url.Values{"action": {"save-task"}, "title": {"Работа"},
		"deadline": {"04/12/2026 12:00"}, "minutes": {"60"}})
	data := testSnapshot(t, s)
	first := data.plan().Blocks[0]
	post(http.StatusSeeOther, pinForm(now, first))
	skip := url.Values{"action": {"skip-occurrence"}, "id": {strconv.Itoa(data.weeklyRules[0].ID)},
		"occurrence_date": {"01/12/2026"}}
	post(http.StatusBadRequest, skip, "Закреплённый блок «Работа»")
	data = testSnapshot(t, s)
	if len(data.weeklyExceptions) != 0 || data.revision != 3 {
		t.Fatalf("the conflicting exception should not be stored: %+v", data)
	}
	pinID := strconv.Itoa(data.pins[0].PinID)
	now = first.End
	post(http.StatusConflict, url.Values{"action": {"complete"},
		"plan_now": {strconv.FormatInt(first.Start.Unix(), 10)}})
	data = testSnapshot(t, s)
	result := data.plan()
	if len(result.Pins) != 0 || len(data.history) != 0 || data.tasks[0].Remaining != 60 ||
		len(result.Blocks) != 1 || result.Blocks[0].Start.Format(dateInput) != "03/12/2026 18:00" {
		t.Fatalf("the missed block must be available to plan again: %+v %+v", result, data)
	}
	post(http.StatusSeeOther, skip)
	// If the system clock goes back, report the now-conflicting pin and let
	// the user release it even though it no longer has a row in the plan.
	now = first.Start.Add(-time.Hour)
	get("Закреплённые блоки", "границы свободного времени", "Снять закрепление")
	post(http.StatusSeeOther, url.Values{"action": {"unpin-block"}, "id": {pinID}})
	if data := testSnapshot(t, s); len(data.pins) != 0 || len(data.weeklyExceptions) != 1 {
		t.Fatalf("unpinning should preserve the series exception: %+v", data)
	}
}
