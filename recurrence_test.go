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

func TestWeeklySeriesAndSingleDateChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weekly.db")
	s := openTestStore(t, path, false)
	clock := func() time.Time { return time.Date(2026, 12, 1, 17, 0, 0, 0, time.Local) }
	s.now = clock
	h := s.handler()
	revision := 0
	post := func(want int, values url.Values) {
		t.Helper()
		if got := postForm(h, revision, values); got != want {
			t.Fatalf("%v: got status %d, want %d", values, got, want)
		}
		if want == http.StatusSeeOther {
			revision++
		}
	}
	get := func(target string, want ...string) {
		t.Helper()
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, target, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: got status %d", target, response.Code)
		}
		for _, fragment := range want {
			if !strings.Contains(response.Body.String(), fragment) {
				t.Errorf("GET %s: missing %q", target, fragment)
			}
		}
	}
	rule := url.Values{"action": {"save-weekly"}, "weekday": {"2", "8"},
		"from_date": {"01/12/2026"}, "until_date": {"10/12/2026"},
		"start_time": {"18:00"}, "end_time": {"20:00"}}
	rule.Set("until_date", "2026-11-30")
	post(http.StatusBadRequest, rule)
	rule.Set("until_date", "10/12/2026")
	rule.Set("end_time", "18:00")
	post(http.StatusBadRequest, rule)
	rule.Set("end_time", "8:00 PM")
	post(http.StatusBadRequest, rule)
	rule.Set("end_time", "20:00")
	post(http.StatusSeeOther, rule)
	ruleID := strconv.Itoa(testSnapshot(t, s).weeklyRules[0].ID)
	get("/", "Еженедельные окна", "Вт, Чт · 18:00–20:00", "Вся серия", "Только этот день",
		`type="text" name="start_time" placeholder="ЧЧ:ММ"`, `type="text" name="end_time" placeholder="ЧЧ:ММ"`,
		`data-calendar="date" value="01/12/2026"`, `data-calendar="date" value="10/12/2026"`)

	post(http.StatusSeeOther, url.Values{"action": {"save-task"}, "title": {"Работа на две недели"},
		"deadline": {"10/12/2026 20:00"}, "minutes": {"500"}})
	post(http.StatusSeeOther, url.Values{"action": {"save-window"},
		"start": {"03/12/2026 19:00"}, "end": {"03/12/2026 20:00"}})
	get("/", "Не хватает 20 мин до дедлайна")
	get("/?mode=calendar", "Еженедельно")
	get("/?mode=calendar&view=week&date=2026-12-07", "Еженедельно", "Не хватает 20 мин до дедлайна")

	post(http.StatusBadRequest, url.Values{"action": {"skip-occurrence"}, "id": {ruleID}, "occurrence_date": {"2026-12-02"}})
	move := url.Values{"action": {"move-occurrence"}, "id": {ruleID}, "occurrence_date": {"01/12/2026"},
		"start": {"14/12/2026 23:00"}, "end": {"15/12/2026 01:00"}}
	post(http.StatusSeeOther, move)
	post(http.StatusSeeOther, url.Values{"action": {"skip-occurrence"}, "id": {ruleID}, "occurrence_date": {"2026-12-08"}})
	get("/", "Не хватает 260 мин до дедлайна", "Окно отменено", "Перенесено на 14/12/2026 23:00")
	get("/?mode=calendar&view=day&date=2026-12-14", "23:00–24:00", "Еженедельно")
	get("/?mode=calendar&view=day&date=2026-12-15", "00:00–01:00", "Еженедельно")
	start, err := parseDate("14/12/2026 23:00")
	if err != nil {
		t.Fatal(err)
	}
	get(fmt.Sprintf("/?mode=calendar&view=day&date=2026-12-14&edit=window&from=%d&until=%d",
		start.Unix(), start.Add(time.Hour).Unix()),
		"Повторяющееся окно", "occurrence=2026-12-01&amp;series="+ruleID+"#weekly-"+ruleID)

	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, path, false)
	s.now = clock
	h = s.handler()
	get("/?series="+ruleID+"&occurrence=2026-12-01", "Не хватает 260 мин до дедлайна",
		`data-calendar="date" value="01/12/2026"`, `value="14/12/2026 23:00"`)
	post(http.StatusSeeOther, url.Values{"action": {"restore-occurrence"}, "id": {ruleID}, "occurrence_date": {"2026-12-08"}})
	get("/", "Не хватает 140 мин до дедлайна")

	rule.Set("id", ruleID)
	rule["weekday"] = []string{"8"}
	post(http.StatusSeeOther, rule)
	data := testSnapshot(t, s)
	if len(data.weeklyExceptions) != 0 || data.plan().Outcomes[0].Missing != 260 {
		t.Fatalf("changing weekdays should remove their old exceptions and recalculate: %+v", data)
	}
	post(http.StatusSeeOther, url.Values{"action": {"complete"}, "plan_now": {strconv.FormatInt(clock().Unix(), 10)}})
	data = testSnapshot(t, s)
	if len(data.history) != 1 || data.history[0].Minutes() != 120 || data.tasks[0].Remaining != 380 ||
		len(data.plan().Blocks) != 1 || data.plan().Blocks[0].Start.Format(dateInput) != "10/12/2026 18:00" {
		t.Fatalf("a completed recurring block should count once and remain occupied: %+v", data)
	}
	post(http.StatusSeeOther, url.Values{"action": {"skip-occurrence"}, "id": {ruleID}, "occurrence_date": {"2026-12-10"}})
	post(http.StatusSeeOther, url.Values{"action": {"remove-weekly"}, "id": {ruleID}})
	data = testSnapshot(t, s)
	if len(data.weeklyRules) != 0 || len(data.weeklyExceptions) != 0 || len(data.windows) != 1 {
		t.Fatalf("removing a series should remove its exceptions and keep one-time windows: %+v", data)
	}
}

func TestOvernightWeeklyWindowFromLastDate(t *testing.T) {
	now := time.Date(2026, 12, 3, 22, 0, 0, 0, time.UTC)
	s := state{
		now:         now,
		weeklyRules: []weeklyRule{{ID: 1, Days: 8, From: "2026-12-03", Until: "2026-12-03", StartMinute: 23 * 60, EndMinute: 60}},
		tasks:       []task{{ID: 1, Deadline: now.Add(3 * time.Hour), Remaining: 120}},
	}
	friday := civilDay(now).AddDate(0, 0, 1)
	windows := s.occurrences(friday, friday.AddDate(0, 0, 1))
	if len(windows) != 1 || windows[0].Date != "2026-12-03" || windows[0].Window.End.Format(dateInput) != "04/12/2026 01:00" {
		t.Fatalf("the last occurrence should carry over into Friday: %+v", windows)
	}
	p := s.plan()
	if len(p.Blocks) != 1 || p.Blocks[0].Minutes() != 120 || p.Outcomes[0].Missing != 0 {
		t.Fatalf("overnight work should count across the date boundary: %+v", p)
	}
}

func TestWeeklyPlanningFindsTimeBeyondCurrentWeek(t *testing.T) {
	now := time.Date(2026, 12, 1, 17, 0, 0, 0, time.UTC)
	s := state{
		now:         now,
		weeklyRules: []weeklyRule{{ID: 1, Days: 2, From: "2027-01-05", StartMinute: 18 * 60, EndMinute: 20 * 60}},
		windows: []interval{{Start: time.Date(2027, 1, 12, 18, 0, 0, 0, time.UTC),
			End: time.Date(2027, 1, 12, 20, 0, 0, 0, time.UTC)}},
		tasks: []task{{ID: 1, Deadline: time.Date(2027, 1, 13, 20, 0, 0, 0, time.UTC), Remaining: 60}},
	}
	p := s.plan()
	if len(p.Blocks) != 1 || p.Blocks[0].Start.Format(dateInput) != "05/01/2027 18:00" {
		t.Fatalf("the earliest recurring window should win over a later one-time window: %+v", p)
	}
}

func TestWeeklyWindowUsesLocalClockAfterOffsetChanges(t *testing.T) {
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	rule := weeklyRule{ID: 1, Days: 64, From: "2026-03-01", StartMinute: 2*60 + 30, EndMinute: 4 * 60}
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, location)
	s := state{now: now, weeklyRules: []weeklyRule{rule}}
	from := civilDay(now)
	got := s.occurrences(from, from.AddDate(0, 0, 15))
	if len(got) != 2 || got[0].Date != "2026-03-01" || got[1].Date != "2026-03-15" ||
		got[0].Window.Start.Format("15:04 -07:00") != "02:30 -05:00" ||
		got[1].Window.Start.Format("15:04 -07:00") != "02:30 -04:00" {
		t.Fatalf("the missing local time should be skipped and later windows keep their clock times: %+v", got)
	}
}

func TestCalendarLabelsPartiallyRecurringWindow(t *testing.T) {
	now := time.Date(2026, 12, 1, 17, 0, 0, 0, time.UTC)
	repeat := interval{Start: now.Add(10 * time.Minute), End: now.Add(20 * time.Minute)}
	oneTime := interval{Start: now.Add(15 * time.Minute), End: now.Add(50 * time.Minute)}
	view := buildCalendar(scheduleSelection{calendar: true, today: true}, now, nil, []interval{repeat, oneTime})
	view.markRecurring([]weeklyOccurrence{{Window: repeat}})
	slot := view.Hours[17].Cells[0].FreeTime
	if len(slot) != 1 || slot[0].Label != "17:10–17:50" || slot[0].RecurrenceLabel != "Часть окна повторяется" {
		t.Fatalf("the merged display should identify partial recurrence: %+v", slot)
	}
}
