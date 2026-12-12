package main

import (
	"context"
	"database/sql"
	"time"
)

const pinsSchema = `
CREATE TABLE pinned_blocks (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	start_at INTEGER NOT NULL,
	end_at INTEGER NOT NULL CHECK (end_at > start_at)
);
CREATE INDEX pinned_blocks_by_task ON pinned_blocks(task_id);
PRAGMA user_version = 4;
`

type pinSelection struct {
	TaskID     int
	Start, End int64
}

func readPins(ctx context.Context, tx *sql.Tx) ([]block, error) {
	var pins []block
	err := readRows(ctx, tx, "SELECT id, task_id, start_at, end_at FROM pinned_blocks ORDER BY start_at, id", func(row *sql.Rows) error {
		var pin block
		var start, end int64
		if err := row.Scan(&pin.PinID, &pin.TaskID, &start, &end); err != nil {
			return err
		}
		pin.Start, pin.End = time.Unix(start, 0), time.Unix(end, 0)
		pins = append(pins, pin)
		return nil
	})
	return pins, err
}

func (s *store) pinBlock(ctx context.Context, tx *sql.Tx, shownAt time.Time, pick pinSelection) error {
	current, actualNow, err := s.stateForShownPlan(ctx, tx, shownAt)
	if err != nil {
		return err
	}
	for _, candidate := range current.plan().Blocks {
		if candidate.PinID != 0 || candidate.TaskID != pick.TaskID ||
			candidate.Start.Unix() != pick.Start || candidate.End.Unix() != pick.End {
			continue
		}
		if candidate.Start.Before(actualNow) {
			return errStale
		}
		for _, other := range current.pins {
			if candidate.Start.Before(other.End) && candidate.End.After(other.Start) {
				return formError("Это время уже пересекается с закреплённым блоком. Сними закрепление перед изменением.")
			}
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO pinned_blocks (task_id, start_at, end_at) VALUES (?, ?, ?)",
			pick.TaskID, pick.Start, pick.End)
		return err
	}
	return formError("Этот блок уже изменился. Выбери блок в текущем расписании.")
}

// Work with the same plan the submitted form used. The live time is also
// needed to prevent pinning a block that has already started in the meantime.
func (s *store) stateForShownPlan(ctx context.Context, tx *sql.Tx, shownAt time.Time) (state, time.Time, error) {
	current, err := readState(ctx, tx)
	if err != nil {
		return state{}, time.Time{}, err
	}
	now := s.localMinute()
	if shownAt.IsZero() || shownAt.After(now) {
		return state{}, time.Time{}, errStale
	}
	current.now = shownAt.In(now.Location())
	return current, now, nil
}

func (edit change) affectsPins() bool {
	switch edit.action {
	case "save-task":
		return edit.task.ID != 0 && edit.task.Remaining > 0
	case "save-window", "save-weekly", "remove-window", "remove-weekly", "move-occurrence", "skip-occurrence", "restore-occurrence":
		return true
	}
	return false
}

func (s *store) writeCheckedChange(ctx context.Context, tx *sql.Tx, revision int64, edit change) error {
	if !edit.affectsPins() {
		return s.writeChange(ctx, tx, revision, edit)
	}
	var hasPins bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pinned_blocks)").Scan(&hasPins); err != nil {
		return err
	}
	if !hasPins {
		return s.writeChange(ctx, tx, revision, edit)
	}
	before, err := readState(ctx, tx)
	if err != nil {
		return err
	}
	before.now = s.localMinute()
	_, original := before.resolvePins()
	if err := s.writeChange(ctx, tx, revision, edit); err != nil {
		return err
	}
	after, err := readState(ctx, tx)
	if err != nil {
		return err
	}
	after.now = before.now
	_, updated := after.resolvePins()
	return checkPinChanges(original, updated)
}

func checkPinChanges(original, updated []pinStatus) error {
	issues := make(map[int]string)
	for _, pin := range original {
		issues[pin.PinID] = pin.Issue
	}
	for _, pin := range updated {
		if pin.Issue != "" && issues[pin.PinID] != pin.Issue {
			return formError(pin.message())
		}
	}
	return nil
}
