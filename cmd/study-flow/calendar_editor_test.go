package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCalendarCreatesAndEditsTasksAndWindows(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "calendar-editor.db"), false)
	s.now = func() time.Time { return time.Date(2023, 12, 31, 17, 0, 0, 0, time.Local) }
	h := s.handler()
	get := func(target string, status int, want ...string) {
		t.Helper()
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, target, nil))
		if response.Code != status {
			t.Fatalf("GET %s: got %d, want %d", target, response.Code, status)
		}
		for _, fragment := range want {
			if !strings.Contains(response.Body.String(), fragment) {
				t.Errorf("GET %s: missing %q", target, fragment)
			}
		}
	}
	const calendar = "/?mode=calendar"
	const change = "/change?mode=calendar"
	const slot = "&slot=2023-12-31T23:00"
	get(calendar, http.StatusOK, `edit=add&amp;slot=2023-12-31T23:00#calendar-editor`)
	get(calendar+"&edit=add"+slot, http.StatusOK, "Что добавить", "31/12/2023 23:00",
		`edit=task&amp;slot=2023-12-31T23:00`, `edit=window&amp;slot=2023-12-31T23:00`)
	get(calendar+"&edit=task"+slot, http.StatusOK, `<dialog open id="calendar-editor"`, "Добавить задачу",
		`value="31/12/2023 23:00"`)
	get(calendar+"&edit=window"+slot, http.StatusOK, "Добавить свободное окно",
		`<dialog open id="calendar-editor"`, `name="slot" value="2023-12-31T23:00"`,
		`value="31/12/2023 23:00"`, `value="01/01/2024 00:00"`)
	get(calendar+"&edit=task&slot=2024-02-30T12:00", http.StatusBadRequest, "Выбери час в календаре")
	lastSlot := calendar + "&view=day&date=9999-12-31&edit=window&slot=9999-12-31T23:00"
	get(lastSlot, http.StatusOK, `value="31/12/9999 23:00"`, `data-calendar value=""`)

	form := url.Values{"action": {"save-task"}, "title": {"Задача <из календаря>"},
		"deadline": {"31/12/2023 23:45"}, "category": {"Учёба"}, "minutes": {"90"}}
	response := submitForm(h, change, 0, form)
	if response.Code != http.StatusSeeOther ||
		response.Header().Get("Location") != calendar+"&view=week&date=2023-12-25#slot-2023-12-31T23:00" {
		t.Fatalf("adding a task: got %d %v", response.Code, response.Header())
	}
	data := testSnapshot(t, s)
	taskID := strconv.Itoa(data.tasks[0].ID)
	get(calendar, http.StatusOK, "23:45</time> Задача &lt;из календаря&gt;", "edit=task&amp;id="+taskID)
	get(calendar+"&edit=task&id="+taskID, http.StatusOK, "Изменить задачу",
		`value="Задача &lt;из календаря&gt;"`, `value="Учёба"`, `value="31/12/2023 23:45"`,
		`value="remove-task" formnovalidate onclick="return confirm(`)
	form.Set("id", taskID)
	form.Set("title", "Перенесённая задача")
	form.Set("deadline", "01/01/2024 00:15")
	response = submitForm(h, change+"&view=week&date=2023-12-25", 1, form)
	if response.Code != http.StatusSeeOther ||
		response.Header().Get("Location") != calendar+"&view=week&date=2024-01-01#slot-2024-01-01T00:00" {
		t.Fatalf("moving a deadline: got %d %v", response.Code, response.Header())
	}
	get("/", http.StatusOK, "Перенесённая задача", `value="01/01/2024 00:15"`)

	window := url.Values{"action": {"save-window"}, "slot": {"2023-12-31T23:00"},
		"start": {"31/12/2023 23:10"}, "end": {"31/12/2023 23:05"}}
	response = submitForm(h, change, 2, window)
	if response.Code != http.StatusBadRequest ||
		!strings.Contains(response.Body.String(), "Конец интервала должен быть позже начала") ||
		!strings.Contains(response.Body.String(), `value="31/12/2023 23:10"`) ||
		!strings.Contains(response.Body.String(), `value="31/12/2023 23:05"`) {
		t.Fatalf("invalid interval should retain the entered data: status %d", response.Code)
	}
	for _, invalid := range []struct{ start, end string }{
		{"31/12/2023 22:59", "31/12/2023 23:10"},
		{"31/12/2023 23:10", "01/01/2024 00:01"},
		{"31/12/2023 23:10", "07/01/2024 23:10"},
		{"01/01/2024 23:10", "01/01/2024 23:30"},
	} {
		window.Set("start", invalid.start)
		window.Set("end", invalid.end)
		response := submitForm(h, change, 2, window)
		if response.Code != http.StatusBadRequest ||
			!strings.Contains(response.Body.String(), "должно целиком помещаться в выбранную ячейку") ||
			!strings.Contains(response.Body.String(), `name="slot" value="2023-12-31T23:00"`) {
			t.Fatalf("out-of-slot window %v: got %d", invalid, response.Code)
		}
	}
	window.Set("start", "31/12/2023 23:10")
	window.Set("end", "01/01/2024 00:00")
	window.Del("slot")
	if response := submitForm(h, change, 2, window); response.Code != http.StatusBadRequest {
		t.Fatalf("adding a calendar interval without a slot: got %d", response.Code)
	}
	window.Set("slot", "2023-12-31T23:00")
	if response := submitForm(h, change, 2, window); response.Code != http.StatusSeeOther {
		t.Fatalf("adding an interval across midnight: got %d", response.Code)
	}
	windowID := strconv.Itoa(testSnapshot(t, s).windows[0].ID)
	start, _ := parseDate("31/12/2023 23:10")
	midnight, _ := parseDate("01/01/2024 00:00")
	span := fmt.Sprintf("&edit=window&from=%d&until=%d", start.Unix(), midnight.Unix())
	get(calendar+span, http.StatusOK, "Изменить свободное окно", `value="01/01/2024 00:00"`)

	if status := postForm(h, 3, url.Values{"action": {"save-window"},
		"start": {"31/12/2023 23:20"}, "end": {"31/12/2023 23:50"}}); status != http.StatusSeeOther {
		t.Fatalf("adding an overlapping interval in Form: got %d", status)
	}
	chooserFragments := []string{"Какое окно изменить", "edit=window&amp;id=" + windowID,
		"31/12/2023 23:10 — 01/01/2024 00:00", "31/12/2023 23:20 — 31/12/2023 23:50"}
	get(calendar+span, http.StatusOK, chooserFragments...)
	window.Set("id", windowID)
	window.Set("end", "01/01/2024 00:45")
	if response := submitForm(h, change, 3, window); response.Code != http.StatusConflict ||
		!strings.Contains(response.Body.String(), `value="01/01/2024 00:45"`) {
		t.Fatalf("stale edit should retain its draft: status %d", response.Code)
	}
	if response := submitForm(h, change, 4, window); response.Code != http.StatusSeeOther {
		t.Fatalf("editing the chosen interval: got %d", response.Code)
	}
	get(calendar+"&view=week&date=2024-01-01", http.StatusOK, "00:00–00:45")
	get("/", http.StatusOK, `value="01/01/2024 00:45"`)
	get(calendar+"&edit=window&id=9999", http.StatusNotFound, "Интервал не найден")
	get(calendar+"&edit=window&from=-9223372036854775808&until=9223372036854775807",
		http.StatusBadRequest, "Некорректный интервал календаря")
	if data := testSnapshot(t, s); len(data.tasks) != 1 || len(data.windows) != 2 || data.revision != 5 {
		t.Fatalf("editing must update the original records once: %+v", data)
	}
	if status := postForm(h, 5, url.Values{"action": {"complete"}, "plan_now": {strconv.FormatInt(s.now().Unix(), 10)}}); status != http.StatusSeeOther {
		t.Fatalf("completing part of a task: got %d", status)
	}
	remove := url.Values{"action": {"remove-task"}, "id": {taskID}}
	if response := submitForm(h, change, 5, remove); response.Code != http.StatusConflict {
		t.Fatalf("stale removal: got %d", response.Code)
	}
	response = submitForm(h, change+"&view=week&date=2024-01-01", 6, remove)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != calendar+"&view=week&date=2024-01-01" {
		t.Fatalf("removing a calendar task: got %d %v", response.Code, response.Header())
	}
	get(calendar+"&edit=task&id="+taskID, http.StatusNotFound, "Задача не найдена")
	if data := testSnapshot(t, s); len(data.tasks) != 0 || len(data.history) != 1 ||
		data.history[0].Title != "Перенесённая задача" {
		t.Fatalf("removing the task must preserve its completed block: %+v", data)
	}
	if status := postForm(h, 7, url.Values{"action": {"save-window"},
		"start": {"01/01/2024 12:00"}, "end": {"08/01/2024 12:00"}}); status != http.StatusSeeOther {
		t.Fatalf("Form should still accept a longer interval: got %d", status)
	}
}

func TestCalendarSlotStartUsesValidLocalTime(t *testing.T) {
	loc, err := time.LoadLocation("Australia/Lord_Howe")
	if err != nil {
		t.Fatal(err)
	}
	bounds, err := calendarSlotWindows("2024-10-06T02:00", loc)
	start, ok := firstCalendarMinute(bounds, loc)
	if err != nil || !ok || start.Format(dateInput) != "06/10/2024 02:30" {
		t.Fatalf("a partially skipped hour should use its first valid minute: %v, %v", start, err)
	}
	if err := validateCalendarWindow("2024-10-06T02:00", interval{Start: start, End: start.Add(30 * time.Minute)}); err != nil {
		t.Fatalf("the rest of the partially skipped hour should be available: %v", err)
	}
	if err := validateCalendarWindow("2024-10-06T02:00", interval{Start: start, End: start.Add(31 * time.Minute)}); err == nil {
		t.Fatal("the interval must not extend past the partially skipped hour")
	}
	loc, err = time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	bounds, err = calendarSlotWindows("2024-03-10T02:00", loc)
	if err != nil || len(bounds) != 0 {
		t.Fatalf("the skipped hour should have no available bounds: %v, %v", bounds, err)
	}
}
