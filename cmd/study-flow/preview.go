package main

import (
	"net/url"
	"slices"
	"strconv"
)

type previewDraft struct {
	Action, Deadline, Message string
	TaskID                    int
	Window                    windowDraft
	Result                    *previewResult
}

type previewResult struct {
	Before, After int
	Changed       bool
	Rows          []previewRow
}

type previewRow struct {
	Before, After outcome
}

func previewPlan(current state, original plan, form url.Values) (previewDraft, error) {
	draft := previewDraft{
		Action: form.Get("scenario"), Deadline: form.Get("deadline"),
		Window: windowDraft{Start: form.Get("start"), End: form.Get("end")},
	}
	draft.TaskID, _ = strconv.Atoi(form.Get("task_id"))
	revision, err := strconv.ParseInt(form.Get("revision"), 10, 64)
	if err != nil || revision != current.revision {
		return draft, errStale
	}
	trial := current
	switch draft.Action {
	case "window":
		window, err := parseInterval(form, 0)
		if err != nil {
			return draft, err
		}
		trial.windows = append(slices.Clone(current.windows), window)
	case "deadline":
		index := slices.IndexFunc(current.tasks, func(t task) bool { return t.ID == draft.TaskID && t.Remaining > 0 })
		if index < 0 {
			return draft, formError("Выбери активную задачу")
		}
		deadline, err := parseDate(draft.Deadline)
		if err != nil {
			return draft, err
		}
		trial.tasks = slices.Clone(current.tasks)
		trial.tasks[index].Deadline = deadline
	default:
		return draft, formError("Выбери сценарий расчёта")
	}
	updated := trial.plan()
	if err := checkPinChanges(original.Pins, updated.Pins); err != nil {
		return draft, err
	}
	if draft.Action == "window" {
		draft.TaskID = 0
	}
	draft.Result = comparePlans(original, updated, draft.TaskID)
	return draft, nil
}

func comparePlans(original, updated plan, selected int) *previewResult {
	result := &previewResult{}
	after := make(map[int]outcome, len(updated.Outcomes))
	for _, row := range updated.Outcomes {
		after[row.ID] = row
	}
	for _, row := range original.Outcomes {
		if row.Remaining == 0 {
			continue
		}
		next := after[row.ID]
		result.Before += row.Missing
		result.After += next.Missing
		changed := row.Missing != next.Missing || row.Overdue != next.Overdue
		result.Changed = result.Changed || changed
		if changed || row.ID == selected {
			result.Rows = append(result.Rows, previewRow{Before: row, After: next})
		}
	}
	return result
}
