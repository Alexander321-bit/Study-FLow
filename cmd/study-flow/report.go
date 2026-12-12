package main

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"time"
)

type weeklyReport struct {
	Now, First, Last             time.Time
	Previous, Next               string
	Current                      bool
	Minutes, StartedBlocks, Peak int
	Days                         []reportDay
	Tasks                        []reportTask
}

type reportDay struct {
	Date    time.Time
	Minutes int
	windows []interval
}

type reportTask struct {
	ID      int
	Title   string
	Minutes int
}

func newWeeklyReport(now time.Time, date *time.Time) weeklyReport {
	current := weekStart(civilDay(now))
	first := current
	if date != nil {
		first = weekStart(*date)
	}
	last := earlier(first.AddDate(0, 0, 6), time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC))
	report := weeklyReport{Now: now, First: first, Last: last, Current: first.Equal(current), Peak: 1}
	if previous := first.AddDate(0, 0, -7); previous.Year() >= 1 {
		report.Previous = "/report?date=" + previous.Format(calendarDate)
	}
	if next := first.AddDate(0, 0, 7); next.Year() <= 9999 {
		report.Next = "/report?date=" + next.Format(calendarDate)
	}
	for day := first; !day.After(last); day = day.AddDate(0, 0, 1) {
		report.Days = append(report.Days, reportDay{Date: day, windows: localDayWindows(day, now.Location())})
	}
	return report
}

func (s *store) weeklyReport(ctx context.Context, date *time.Time) (weeklyReport, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return weeklyReport{}, err
	}
	defer tx.Rollback()
	now := s.localMinute()
	report := newWeeklyReport(now, date)
	windows := localTimeWindows(report.First, report.Last.AddDate(0, 0, 1), now.Location())
	if len(windows) != 0 {
		history, err := readBlocks(ctx, tx, `SELECT title, task_id, start_at, end_at FROM history
			WHERE start_at < ? AND end_at > ? ORDER BY id`, windows[len(windows)-1].End.Unix(), windows[0].Start.Unix())
		if err != nil {
			return weeklyReport{}, err
		}
		report.summarize(history)
	}
	return report, tx.Commit()
}

func (r *weeklyReport) summarize(history []block) {
	tasks := make(map[int]reportTask)
	for _, b := range history {
		var minutes int
		for i := range r.Days {
			day := &r.Days[i]
			for _, window := range day.windows {
				start := later(b.Start, window.Start)
				end := earlier(b.End, window.End)
				if !start.Before(end) {
					continue
				}
				part := b.minutesInPart(start, end)
				day.Minutes += part
				minutes += part
				if start.Equal(b.Start) {
					r.StartedBlocks++
				}
			}
		}
		if minutes > 0 {
			r.Minutes += minutes
			tasks[b.TaskID] = reportTask{ID: b.TaskID, Title: b.Title, Minutes: tasks[b.TaskID].Minutes + minutes}
		}
	}
	for _, day := range r.Days {
		r.Peak = max(r.Peak, day.Minutes)
	}
	for _, task := range tasks {
		r.Tasks = append(r.Tasks, task)
	}
	slices.SortFunc(r.Tasks, func(a, b reportTask) int {
		if order := cmp.Compare(b.Minutes, a.Minutes); order != 0 {
			return order
		}
		if order := cmp.Compare(a.Title, b.Title); order != 0 {
			return order
		}
		return cmp.Compare(a.ID, b.ID)
	})
}
