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

func TestHistoryShowsOnlyRecentCompletions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	s := openTestStore(t, path, false)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.Local)
	clock := func() time.Time { return now }
	s.now = clock
	h := s.handler()
	post := func(revision int, values url.Values) {
		t.Helper()
		if got := postForm(h, revision, values); got != http.StatusSeeOther {
			t.Fatalf("%v: got status %d", values, got)
		}
	}
	post(0, url.Values{"action": {"save-task"}, "title": {"Завершена последним блоком"},
		"deadline": {"01/12/2026 13:00"}, "minutes": {"30"}})
	for i := 1; i <= 11; i++ {
		post(i, url.Values{"action": {"save-task"}, "title": {fmt.Sprintf("Закрытая задача %02d", i)},
			"deadline": {"01/12/2026 15:00"}, "minutes": {"0"}})
	}
	post(12, url.Values{"action": {"save-window"},
		"start": {"01/12/2026 12:00"}, "end": {"01/12/2026 13:00"}})

	for i := 1; i <= 6; i++ {
		start := now
		if i > 1 {
			start = now.AddDate(0, 0, -i)
		}
		if _, err := s.db.Exec("INSERT INTO history (task_id, title, start_at, end_at) VALUES (1, ?, ?, ?)",
			fmt.Sprintf("Записанный блок %02d", i), start.Unix(), start.Add(30*time.Minute).Unix()); err != nil {
			t.Fatal(err)
		}
	}
	blocks := testSnapshot(t, s).plan().Blocks
	if len(blocks) != 1 || !blocks[0].Start.Equal(now.Add(30*time.Minute)) {
		t.Fatalf("the old block must still occupy its time: %v", blocks)
	}
	post(13, url.Values{"action": {"complete"}, "plan_now": {strconv.FormatInt(now.Unix(), 10)}})

	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, path, false)
	s.now = clock
	data := testSnapshot(t, s)
	if len(data.tasks) != 12 || len(data.history) != 7 {
		t.Fatalf("all the original records should be kept: %+v", data)
	}

	response := httptest.NewRecorder()
	s.handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	_, history, found := strings.Cut(response.Body.String(), "<h2>История выполнения</h2>")
	history, _, closed := strings.Cut(history, "</section>")
	tasks, blocksHTML, grouped := strings.Cut(history, "<h3>Выполненные блоки</h3>")
	if response.Code != http.StatusOK || !found || !closed || !grouped {
		t.Fatalf("expected both history lists, got status %d", response.Code)
	}
	wantTasks := []string{"Завершена последним блоком"}
	for i := 11; i >= 3; i-- {
		wantTasks = append(wantTasks, fmt.Sprintf("Закрытая задача %02d", i))
	}
	wantBlocks := []string{"Завершена последним блоком"}
	for i := 6; i >= 3; i-- {
		wantBlocks = append(wantBlocks, fmt.Sprintf("Записанный блок %02d", i))
	}
	for _, list := range []struct {
		html string
		want []string
	}{
		{tasks, wantTasks}, {blocksHTML, wantBlocks},
	} {
		if got := strings.Count(list.html, "<li>"); got != len(list.want) {
			t.Fatalf("got %d history entries, want %d", got, len(list.want))
		}
		remaining := list.html
		for _, title := range list.want {
			var found bool
			_, remaining, found = strings.Cut(remaining, "<strong>"+title+"</strong>")
			if !found {
				t.Fatalf("missing or out-of-order entry %q in %s", title, list.html)
			}
		}
	}
}
