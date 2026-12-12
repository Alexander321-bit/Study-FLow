package main

import (
	"slices"
	"time"
)

type task struct {
	ID        int
	Title     string
	Deadline  time.Time
	Remaining int
	Category  string
}

type interval struct {
	ID         int
	Start, End time.Time
}

type block struct {
	Title      string
	TaskID     int
	Start, End time.Time
	PinID      int
}

func (b block) Minutes() int {
	return int(b.End.Sub(b.Start) / time.Minute)
}

// Attribute each whole minute to the part where it finishes. Splitting
// at a historical time-zone boundary with seconds must preserve the total.
func (b block) minutesInPart(start, end time.Time) int {
	return int(end.Sub(b.Start)/time.Minute - start.Sub(b.Start)/time.Minute)
}

type outcome struct {
	task
	Planned, Missing int
	Overdue          bool
}

type plan struct {
	Blocks   []block
	Outcomes []outcome
	Pins     []pinStatus
}

func mergeWindows(availability []interval) []interval {
	windows := slices.Clone(availability)
	slices.SortFunc(windows, func(a, b interval) int { return a.Start.Compare(b.Start) })
	merged := windows[:0]
	for _, window := range windows {
		if !window.Start.Before(window.End) {
			continue
		}
		if n := len(merged); n > 0 && !window.Start.After(merged[n-1].End) {
			merged[n-1].End = later(merged[n-1].End, window.End)
			continue
		}
		merged = append(merged, window)
	}
	return merged
}

func buildPlan(now time.Time, tasks []task, availability []interval) plan {
	free := mergeWindows(availability)
	first := 0
	for first < len(free) && !free[first].End.After(now) {
		first++
	}
	if first < len(free) && free[first].Start.Before(now) {
		free[first].Start = now
	}

	ordered := slices.Clone(tasks)
	slices.SortStableFunc(ordered, func(a, b task) int { return a.Deadline.Compare(b.Deadline) })
	var result plan
	for _, t := range ordered {
		row := outcome{task: t, Missing: t.Remaining, Overdue: t.Remaining > 0 && !t.Deadline.After(now)}
		for first < len(free) && row.Missing > 0 && free[first].Start.Before(t.Deadline) {
			window := &free[first]
			available := window.End.Sub(window.Start)
			if available < time.Minute {
				first++
				continue
			}
			beforeDeadline := min(available, t.Deadline.Sub(window.Start))
			minutes := min(row.Missing, int(beforeDeadline/time.Minute))
			if minutes == 0 {
				// Leave the window intact for tasks with later deadlines.
				break
			}
			end := window.Start.Add(time.Duration(minutes) * time.Minute)
			result.Blocks = append(result.Blocks, block{Title: t.Title, TaskID: t.ID, Start: window.Start, End: end})
			row.Missing -= minutes
			window.Start = end
		}
		row.Planned = t.Remaining - row.Missing
		result.Outcomes = append(result.Outcomes, row)
	}
	return result
}

// A completed block still occupies its original time on later recalculations.
func unworkedWindows(availability []interval, history []block) []interval {
	if len(history) == 0 {
		return availability
	}
	var available []interval
	first := 0
	for _, window := range mergeWindows(availability) {
		start := window.Start
		for first < len(history) {
			done := history[first]
			if !done.End.After(start) {
				first++
				continue
			}
			if !done.Start.Before(window.End) {
				break
			}
			if done.Start.After(start) {
				available = append(available, interval{Start: start, End: done.Start})
			}
			start = done.End
			if !start.Before(window.End) {
				break
			}
			first++
		}
		if start.Before(window.End) {
			available = append(available, interval{Start: start, End: window.End})
		}
	}
	return available
}
