package main

import (
	"fmt"
	"slices"
	"time"
)

type pinStatus struct {
	block
	Issue string
}

func (s state) resolvePins() (reserved []block, statuses []pinStatus) {
	if len(s.pins) == 0 {
		return nil, nil
	}
	tasks := make(map[int]task, len(s.tasks))
	for _, task := range s.tasks {
		tasks[task.ID] = task
	}
	minutes := make(map[int]int)
	for _, pin := range s.pins {
		if !pin.End.After(s.now) {
			continue
		}
		task := tasks[pin.TaskID]
		pin.Title = task.Title
		status := pinStatus{block: pin}
		switch {
		case pin.End.After(task.Deadline):
			status.Issue = "блок заканчивается после дедлайна"
		case pin.Minutes() > task.Remaining-minutes[pin.TaskID]:
			status.Issue = "у задачи осталось меньше минут, чем закреплено"
		case len(reserved) > 0 && pin.Start.Before(reserved[len(reserved)-1].End):
			status.Issue = "время пересекается с другим закреплённым блоком"
		case !s.pinFitsAvailability(pin):
			status.Issue = "блок выходит за границы свободного времени или пересекается с выполненной работой"
		}
		if status.Issue == "" {
			reserved = append(reserved, pin)
			minutes[pin.TaskID] += pin.Minutes()
		}
		statuses = append(statuses, status)
	}
	return reserved, statuses
}

func (s state) pinFitsAvailability(pin block) bool {
	location := s.now.Location()
	startDay := civilDay(pin.Start.In(location))
	endDay := civilDay(pin.End.In(location))
	// A clock change can briefly enter the previous or following date.
	from := earlier(startDay, endDay).AddDate(0, 0, -1)
	until := later(startDay, endDay).AddDate(0, 0, 2)
	windows := s.calendarAvailability(from, until)
	for _, window := range mergeWindows(unworkedWindows(windows, s.history)) {
		if !pin.Start.Before(window.Start) && !pin.End.After(window.End) {
			return true
		}
	}
	return false
}

func (p pinStatus) message() string {
	return fmt.Sprintf("Закреплённый блок «%s» (%s – %s): %s. Сними закрепление в расписании и выбери подходящее время.",
		p.Title, p.Start.Format(dateInput), p.End.Format(dateInput), p.Issue)
}

func buildPlanAroundPins(now time.Time, tasks []task, availability []interval, pins []block) plan {
	if len(pins) == 0 {
		return buildPlan(now, tasks, availability)
	}
	minutes := make(map[int]int)
	for _, pin := range pins {
		minutes[pin.TaskID] += pin.Minutes()
	}
	work := slices.Clone(tasks)
	for i := range work {
		work[i].Remaining -= minutes[work[i].ID]
	}
	result := buildPlan(now, work, unworkedWindows(availability, pins))
	for i := range result.Outcomes {
		row := &result.Outcomes[i]
		row.Remaining += minutes[row.ID]
		row.Planned += minutes[row.ID]
	}
	result.Blocks = append(result.Blocks, pins...)
	slices.SortFunc(result.Blocks, func(a, b block) int { return a.Start.Compare(b.Start) })
	return result
}
