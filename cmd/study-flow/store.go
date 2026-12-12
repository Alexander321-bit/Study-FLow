package main

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

const schemaV0 = `
CREATE TABLE IF NOT EXISTS settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    demo INTEGER NOT NULL CHECK (demo IN (0, 1)),
    now INTEGER NOT NULL,
    revision INTEGER NOT NULL DEFAULT 0 CHECK (revision >= 0)
);
CREATE TABLE IF NOT EXISTS tasks (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    title TEXT NOT NULL,
    deadline INTEGER NOT NULL,
    remaining INTEGER NOT NULL CHECK (remaining BETWEEN 0 AND 100000)
);
CREATE TABLE IF NOT EXISTS availability (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    start_at INTEGER NOT NULL,
    end_at INTEGER NOT NULL CHECK (end_at > start_at)
);
CREATE TABLE IF NOT EXISTS history (
    id INTEGER PRIMARY KEY,
    task_id INTEGER NOT NULL,
    title TEXT NOT NULL,
    start_at INTEGER NOT NULL,
    end_at INTEGER NOT NULL CHECK (end_at > start_at)
);
`

var (
	errStale    = errors.New("План уже изменился. Повтори действие на обновлённой странице.")
	errWrongDB  = errors.New("Этот файл относится к старому демонстрационному режиму. Укажи путь к личной базе.")
	errNoTask   = formError("Задача не найдена")
	errNoWindow = formError("Интервал не найден")
)

type store struct {
	classroom *classroomClient
	db        *sql.DB
	now       func() time.Time
}

type state struct {
	now              time.Time
	tasks            []task
	windows          []interval
	history          []block
	recentTasks      []task
	recentBlocks     []block
	revision         int64
	weeklyRules      []weeklyRule
	weeklyExceptions map[occurrenceKey]weeklyException
	pins             []block
}

func (s state) plan() plan {
	reserved, statuses := s.resolvePins()
	var result plan
	if len(s.weeklyRules) > 0 {
		result = s.planWithRecurrence(reserved)
	} else {
		result = buildPlanAroundPins(s.now, s.tasks, unworkedWindows(s.windows, s.history), reserved)
	}
	result.Pins = statuses
	return result
}

func openStore(ctx context.Context, path string) (*store, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	file := url.URL{Path: filepath.ToSlash(path)}
	db, err := sql.Open("sqlite3", "file:"+file.EscapedPath()+"?_busy_timeout=5000&_foreign_keys=on")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &store{db: db, now: time.Now}
	if err := s.initialize(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *store) initialize(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, schemaV0); err != nil {
		return err
	}
	// Legacy columns remain in the schema so existing personal databases can be reused.
	if _, err := tx.ExecContext(ctx, "INSERT INTO settings (id, demo, now) VALUES (1, 0, 0) ON CONFLICT(id) DO NOTHING"); err != nil {
		return err
	}
	var demo bool
	if err := tx.QueryRowContext(ctx, "SELECT demo FROM settings WHERE id = 1").Scan(&demo); err != nil {
		return err
	}
	if demo {
		return errWrongDB
	}
	var version int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	switch version {
	case 0:
		if _, err := tx.ExecContext(ctx, `ALTER TABLE tasks ADD COLUMN category TEXT NOT NULL DEFAULT '';
			PRAGMA user_version = 1`); err != nil {
			return err
		}
		fallthrough
	case 1:
		if _, err := tx.ExecContext(ctx, `ALTER TABLE tasks ADD COLUMN completed_revision INTEGER;
			CREATE INDEX completed_tasks_order ON tasks (completed_revision DESC, id DESC) WHERE remaining = 0;
			PRAGMA user_version = 2`); err != nil {
			return err
		}
		fallthrough
	case 2:
		if _, err := tx.ExecContext(ctx, weeklySchema); err != nil {
			return err
		}
		fallthrough
	case 3:
		if _, err := tx.ExecContext(ctx, pinsSchema); err != nil {
			return err
		}
		fallthrough
	case 4:
		if _, err := tx.ExecContext(ctx, `CREATE TABLE classroom_imports (
			course_id TEXT NOT NULL, work_id TEXT NOT NULL,
			task_id INTEGER NOT NULL UNIQUE REFERENCES tasks(id) ON DELETE CASCADE,
			PRIMARY KEY (course_id, work_id)
		);
		PRAGMA user_version = 5;`); err != nil {
			return err
		}
	case 5:
	default:
		return errors.New("база создана более новой версией Study Flow")
	}
	return tx.Commit()
}

func (s *store) snapshot(ctx context.Context) (state, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return state{}, err
	}
	defer tx.Rollback()
	result, err := readState(ctx, tx)
	if err != nil {
		return state{}, err
	}
	result.now = s.localMinute()
	// Older completed tasks have no recorded completion order. They follow
	// newer records, using creation order as a fallback.
	result.recentTasks, err = readTasks(ctx, tx, `SELECT id, title, deadline, remaining, category
		FROM tasks WHERE remaining = 0 ORDER BY completed_revision DESC, id DESC LIMIT 10`)
	if err != nil {
		return state{}, err
	}
	result.recentBlocks, err = readBlocks(ctx, tx,
		"SELECT title, task_id, start_at, end_at FROM history ORDER BY id DESC LIMIT 5")
	if err != nil {
		return state{}, err
	}
	return result, tx.Commit()
}

func readState(ctx context.Context, tx *sql.Tx) (state, error) {
	var result state
	if err := tx.QueryRowContext(ctx, "SELECT revision FROM settings WHERE id = 1").
		Scan(&result.revision); err != nil {
		return state{}, err
	}

	var err error
	result.tasks, err = readTasks(ctx, tx, "SELECT id, title, deadline, remaining, category FROM tasks ORDER BY id")
	if err != nil {
		return state{}, err
	}

	if err := readRows(ctx, tx, "SELECT id, start_at, end_at FROM availability ORDER BY id", func(row *sql.Rows) error {
		var id int
		var start, end int64
		if err := row.Scan(&id, &start, &end); err != nil {
			return err
		}
		result.windows = append(result.windows, interval{id, time.Unix(start, 0), time.Unix(end, 0)})
		return nil
	}); err != nil {
		return state{}, err
	}

	result.history, err = readBlocks(ctx, tx,
		"SELECT title, task_id, start_at, end_at FROM history ORDER BY start_at, id")
	if err != nil {
		return state{}, err
	}
	if err := readWeekly(ctx, tx, &result); err != nil {
		return state{}, err
	}
	result.pins, err = readPins(ctx, tx)
	if err != nil {
		return state{}, err
	}
	return result, nil
}

func readTasks(ctx context.Context, tx *sql.Tx, query string) ([]task, error) {
	var tasks []task
	err := readRows(ctx, tx, query, func(row *sql.Rows) error {
		var t task
		var deadline int64
		if err := row.Scan(&t.ID, &t.Title, &deadline, &t.Remaining, &t.Category); err != nil {
			return err
		}
		t.Deadline = time.Unix(deadline, 0)
		tasks = append(tasks, t)
		return nil
	})
	return tasks, err
}

func readBlocks(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]block, error) {
	var blocks []block
	err := readRows(ctx, tx, query, func(row *sql.Rows) error {
		var b block
		var start, end int64
		if err := row.Scan(&b.Title, &b.TaskID, &start, &end); err != nil {
			return err
		}
		b.Start, b.End = time.Unix(start, 0), time.Unix(end, 0)
		blocks = append(blocks, b)
		return nil
	}, args...)
	return blocks, err
}

func readRows(ctx context.Context, tx *sql.Tx, query string, scan func(*sql.Rows) error, args ...any) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (s *store) apply(ctx context.Context, revision int64, edit change) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Claim the revision with the first write so concurrent requests cannot both use it.
	result, err := tx.ExecContext(ctx,
		"UPDATE settings SET revision = revision + 1 WHERE id = 1 AND revision = ?", revision)
	if err := requireRow(result, err, errStale); err != nil {
		return err
	}
	if err := s.writeCheckedChange(ctx, tx, revision+1, edit); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) writeChange(ctx context.Context, tx *sql.Tx, revision int64, edit change) error {
	switch edit.action {
	case "save-task":
		t := edit.task
		if t.ID == 0 {
			_, err := tx.ExecContext(ctx, `INSERT INTO tasks (title, deadline, remaining, category, completed_revision)
				VALUES (?, ?, ?, ?, CASE WHEN ? = 0 THEN ? END)`,
				t.Title, t.Deadline.Unix(), t.Remaining, t.Category, t.Remaining, revision)
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE tasks SET title = ?, deadline = ?, remaining = ?, category = ?,
			completed_revision = CASE WHEN ? > 0 THEN NULL WHEN remaining = 0 THEN completed_revision ELSE ? END
			WHERE id = ?`, t.Title, t.Deadline.Unix(), t.Remaining, t.Category, t.Remaining, revision, t.ID)
		if err := requireRow(result, err, errNoTask); err != nil {
			return err
		}
		if t.Remaining == 0 {
			_, err = tx.ExecContext(ctx, "DELETE FROM pinned_blocks WHERE task_id = ?", t.ID)
		}
		return err
	case "remove-task":
		result, err := tx.ExecContext(ctx, "DELETE FROM tasks WHERE id = ?", edit.task.ID)
		return requireRow(result, err, errNoTask)
	case "save-window":
		w := edit.window
		if w.ID == 0 {
			_, err := tx.ExecContext(ctx, "INSERT INTO availability (start_at, end_at) VALUES (?, ?)", w.Start.Unix(), w.End.Unix())
			return err
		}
		result, err := tx.ExecContext(ctx, "UPDATE availability SET start_at = ?, end_at = ? WHERE id = ?",
			w.Start.Unix(), w.End.Unix(), w.ID)
		return requireRow(result, err, errNoWindow)
	case "remove-window":
		result, err := tx.ExecContext(ctx, "DELETE FROM availability WHERE id = ?", edit.window.ID)
		return requireRow(result, err, errNoWindow)
	case "save-weekly":
		return saveWeeklyRule(ctx, tx, edit.weekly)
	case "remove-weekly":
		result, err := tx.ExecContext(ctx, "DELETE FROM weekly_rules WHERE id = ?", edit.weekly.ID)
		return requireRow(result, err, errNoWeeklyRule)
	case "move-occurrence", "skip-occurrence", "restore-occurrence":
		return changeOccurrence(ctx, tx, edit.action, edit.exception)
	case "complete":
		return s.completeNext(ctx, tx, edit.now)
	case "pin-block":
		return s.pinBlock(ctx, tx, edit.now, edit.pin)
	case "unpin-block":
		result, err := tx.ExecContext(ctx, "DELETE FROM pinned_blocks WHERE id = ?", edit.pinID)
		return requireRow(result, err, formError("Закреплённый блок не найден"))
	default:
		return formError("Неизвестное действие")
	}
}

func (s *store) completeNext(ctx context.Context, tx *sql.Tx, shownAt time.Time) error {
	current, actualNow, err := s.stateForShownPlan(ctx, tx, shownAt)
	if err != nil {
		return err
	}
	blocks := current.plan().Blocks
	if len(blocks) == 0 {
		return formError("Нет запланированных блоков")
	}

	b := blocks[0]
	if b.PinID != 0 && !b.End.After(actualNow) {
		return errStale
	}
	minutes := b.Minutes()
	result, err := tx.ExecContext(ctx, `UPDATE tasks SET remaining = remaining - ?,
		completed_revision = CASE WHEN remaining = ? THEN ? END WHERE id = ?`,
		minutes, minutes, current.revision, b.TaskID)
	if err := requireRow(result, err, errNoTask); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO history (task_id, title, start_at, end_at) VALUES (?, ?, ?, ?)",
		b.TaskID, b.Title, b.Start.Unix(), b.End.Unix()); err != nil {
		return err
	}
	if b.PinID != 0 {
		if _, err := tx.ExecContext(ctx, "DELETE FROM pinned_blocks WHERE id = ?", b.PinID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM pinned_blocks WHERE task_id = ? AND (SELECT remaining FROM tasks WHERE id = ?) = 0",
		b.TaskID, b.TaskID); err != nil {
		return err
	}
	return nil
}

func (s *store) localMinute() time.Time {
	return s.now().In(time.Local).Truncate(time.Minute)
}

func requireRow(result sql.Result, err, missing error) error {
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed == 0 {
		return missing
	}
	return err
}
