package main

import (
	"fmt"
	"net/url"
	"strconv"
	"time"
)

type windowDraft struct {
	Start, End string
}

type calendarEditor struct {
	Kind, Heading, ID, Message string
	HasID                      bool
	Task                       taskDraft
	Window                     windowDraft
	Slot, SlotLabel            string
	Choices                    []calendarWindowChoice
}

type calendarWindowChoice struct {
	interval
	RuleID int
	Date   string
}

func taskFields(t task) taskDraft {
	return taskDraft{Title: t.Title, Category: t.Category, Deadline: t.Deadline.Format(dateInput),
		Minutes: strconv.Itoa(t.Remaining)}
}

func windowFields(w interval) windowDraft {
	return windowDraft{Start: w.Start.Format(dateInput), End: w.End.Format(dateInput)}
}

func calendarForm(kind string, editing bool) *calendarEditor {
	editor := &calendarEditor{Kind: kind, HasID: editing}
	if kind == "task" {
		editor.Heading = "Добавить задачу"
		if editing {
			editor.Heading = "Изменить задачу"
		}
	} else {
		editor.Heading = "Добавить свободное окно"
		if editing {
			editor.Heading = "Изменить свободное окно"
		}
	}
	return editor
}

func calendarFormFromPost(form url.Values, message string) *calendarEditor {
	kind := "task"
	if form.Get("action") == "save-window" {
		kind = "window"
	}
	editor := calendarForm(kind, form.Has("id"))
	editor.ID, editor.Message = form.Get("id"), message
	editor.Slot = form.Get("slot")
	editor.Task = taskDraft{Title: form.Get("title"), Category: form.Get("category"),
		Deadline: form.Get("deadline"), Minutes: form.Get("minutes")}
	editor.Window = windowDraft{Start: form.Get("start"), End: form.Get("end")}
	return editor
}

func openCalendarEditor(query url.Values, state state) (*calendarEditor, error) {
	kind := query.Get("edit")
	switch kind {
	case "":
		return nil, nil
	case "add", "task", "window":
	default:
		return nil, formError("Выбери действие в календаре")
	}
	if raw := query.Get("id"); raw != "" {
		id, err := strconv.Atoi(raw)
		if err != nil || id <= 0 || kind == "add" {
			return nil, formError("Некорректный идентификатор записи")
		}
		editor := calendarForm(kind, true)
		editor.ID = strconv.Itoa(id)
		if kind == "task" {
			for _, task := range state.tasks {
				if task.ID == id && task.Remaining > 0 {
					editor.Task = taskFields(task)
					return editor, nil
				}
			}
			return nil, errNoTask
		}
		for _, window := range state.windows {
			if window.ID == id {
				editor.Window = windowFields(window)
				return editor, nil
			}
		}
		return nil, errNoWindow
	}
	if kind == "window" && query.Has("from") {
		return chooseCalendarWindow(query, state)
	}

	slot := query.Get("slot")
	location := state.now.Location()
	slots, err := calendarSlotWindows(slot, location)
	if err != nil {
		return nil, err
	}
	selected, ok := firstCalendarMinute(slots, location)
	if !ok {
		return nil, formError("В местном часовом поясе этого часа нет")
	}
	if kind == "add" {
		return &calendarEditor{Kind: kind, Heading: "Что добавить", Slot: slot,
			SlotLabel: selected.Format(dateInput)}, nil
	}

	editor := calendarForm(kind, false)
	editor.Task.Deadline = selected.Format(dateInput)
	if kind == "window" {
		editor.Slot = slot
		editor.Window.Start = selected.Format(dateInput)
		for _, bounds := range slots {
			if selected.Before(bounds.Start) || !selected.Before(bounds.End) {
				continue
			}
			if proposed := bounds.End.In(location); proposed.Year() <= 9999 {
				if end, err := time.ParseInLocation(dateInput, proposed.Format(dateInput), location); err == nil && end.Equal(proposed) {
					editor.Window.End = proposed.Format(dateInput)
				}
			}
			break
		}
	}
	return editor, nil
}

func chooseCalendarWindow(query url.Values, state state) (*calendarEditor, error) {
	from, errFrom := strconv.ParseInt(query.Get("from"), 10, 64)
	until, errUntil := strconv.ParseInt(query.Get("until"), 10, 64)
	earliest := time.Date(0, 12, 31, 0, 0, 0, 0, time.UTC).Unix()
	latest := time.Date(10000, 1, 2, 0, 0, 0, 0, time.UTC).Unix()
	if errFrom != nil || errUntil != nil || from < earliest || until > latest ||
		from >= until || until-from > int64(time.Hour/time.Second) {
		return nil, formError("Некорректный интервал календаря")
	}
	var choices []calendarWindowChoice
	for _, window := range state.windows {
		if window.Start.Unix() < until && window.End.Unix() > from {
			choices = append(choices, calendarWindowChoice{interval: window})
		}
	}
	location := state.now.Location()
	first := civilDay(time.Unix(from, 0).In(location))
	last := civilDay(time.Unix(until-1, 0).In(location))
	for _, occurrence := range state.occurrences(earlier(first, last), later(first, last).AddDate(0, 0, 1)) {
		if occurrence.Window.Start.Unix() < until && occurrence.Window.End.Unix() > from {
			choices = append(choices, calendarWindowChoice{interval: occurrence.Window, RuleID: occurrence.RuleID, Date: occurrence.Date})
		}
	}
	switch len(choices) {
	case 0:
		return nil, errNoWindow
	case 1:
		if choices[0].RuleID != 0 {
			return &calendarEditor{Kind: "choose-window", Heading: "Повторяющееся окно", Choices: choices}, nil
		}
		editor := calendarForm("window", true)
		editor.ID = strconv.Itoa(choices[0].ID)
		editor.Window = windowFields(choices[0].interval)
		return editor, nil
	default:
		return &calendarEditor{Kind: "choose-window", Heading: "Какое окно изменить", Choices: choices}, nil
	}
}

func calendarSlotWindows(value string, location *time.Location) ([]interval, error) {
	wallTime, err := time.Parse(calendarSlotFormat, value)
	if err != nil || wallTime.Year() < 1 || wallTime.Minute() != 0 || wallTime.Format(calendarSlotFormat) != value {
		return nil, formError("Выбери час в календаре")
	}
	return localTimeWindows(wallTime, wallTime.Add(time.Hour), location), nil
}

func validateCalendarWindow(slot string, window interval) error {
	bounds, err := calendarSlotWindows(slot, window.Start.Location())
	if err != nil {
		return err
	}
	for _, row := range bounds {
		if !window.Start.Before(row.Start) && !window.End.After(row.End) {
			return nil
		}
	}
	return formError("Новое окно должно целиком помещаться в выбранную ячейку календаря")
}

func firstCalendarMinute(slots []interval, location *time.Location) (time.Time, bool) {
	for _, slot := range slots {
		first := slot.Start.In(location)
		if seconds := first.Second(); seconds != 0 {
			first = first.Add(time.Duration(60-seconds) * time.Second)
		}
		if first.Before(slot.End) {
			// Resolve this wall time the same way as the shared form parser.
			parsed, err := time.ParseInLocation(dateInput, first.Format(dateInput), location)
			if err == nil && parsed.Format(dateInput) == first.Format(dateInput) {
				return parsed, true
			}
		}
	}
	return time.Time{}, false
}

func calendarSlotID(t time.Time) string {
	return fmt.Sprintf("slot-%sT%02d:00", t.Format(calendarDate), t.Hour())
}
