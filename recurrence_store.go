package main

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const weeklySchema = `
CREATE TABLE weekly_rules (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	days INTEGER NOT NULL CHECK (days BETWEEN 1 AND 127),
	from_date TEXT NOT NULL,
	until_date TEXT NOT NULL,
	start_minute INTEGER NOT NULL CHECK (start_minute BETWEEN 0 AND 1439),
	end_minute INTEGER NOT NULL CHECK (end_minute BETWEEN 0 AND 1439),
	CHECK (until_date = '' OR until_date >= from_date),
	CHECK (start_minute <> end_minute)
);
CREATE TABLE weekly_exceptions (
	rule_id INTEGER NOT NULL REFERENCES weekly_rules(id) ON DELETE CASCADE,
	date TEXT NOT NULL,
	start_at INTEGER,
	end_at INTEGER,
	PRIMARY KEY (rule_id, date),
	CHECK ((start_at IS NULL AND end_at IS NULL) OR
		(start_at IS NOT NULL AND end_at IS NOT NULL AND end_at > start_at))
);
PRAGMA user_version = 3;
`

const weeklyColumns = "id, days, from_date, until_date, start_minute, end_minute"

var errNoWeeklyRule = formError("Еженедельная серия не найдена")

func scanWeeklyRule(row interface{ Scan(...any) error }) (weeklyRule, error) {
	var rule weeklyRule
	err := row.Scan(&rule.ID, &rule.Days, &rule.From, &rule.Until, &rule.StartMinute, &rule.EndMinute)
	return rule, err
}

func readWeekly(ctx context.Context, tx *sql.Tx, data *state) error {
	if err := readRows(ctx, tx, "SELECT "+weeklyColumns+" FROM weekly_rules ORDER BY id", func(row *sql.Rows) error {
		rule, err := scanWeeklyRule(row)
		if err == nil {
			data.weeklyRules = append(data.weeklyRules, rule)
		}
		return err
	}); err != nil {
		return err
	}
	data.weeklyExceptions = make(map[occurrenceKey]weeklyException)
	return readRows(ctx, tx, "SELECT rule_id, date, start_at, end_at FROM weekly_exceptions", func(row *sql.Rows) error {
		var exception weeklyException
		var start, end sql.NullInt64
		if err := row.Scan(&exception.RuleID, &exception.Date, &start, &end); err != nil {
			return err
		}
		exception.Cancelled = !start.Valid
		if start.Valid {
			exception.Window = interval{Start: time.Unix(start.Int64, 0), End: time.Unix(end.Int64, 0)}
		}
		data.weeklyExceptions[exception.occurrenceKey] = exception
		return nil
	})
}

func saveWeeklyRule(ctx context.Context, tx *sql.Tx, rule weeklyRule) error {
	if rule.ID == 0 {
		_, err := tx.ExecContext(ctx, `INSERT INTO weekly_rules (days, from_date, until_date, start_minute, end_minute)
			VALUES (?, ?, ?, ?, ?)`, rule.Days, rule.From, rule.Until, rule.StartMinute, rule.EndMinute)
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE weekly_rules SET days = ?, from_date = ?, until_date = ?,
		start_minute = ?, end_minute = ? WHERE id = ?`, rule.Days, rule.From, rule.Until, rule.StartMinute, rule.EndMinute, rule.ID)
	if err := requireRow(result, err, errNoWeeklyRule); err != nil {
		return err
	}

	rows, err := tx.QueryContext(ctx, "SELECT date FROM weekly_exceptions WHERE rule_id = ?", rule.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var removed []string
	for rows.Next() {
		var date string
		if err := rows.Scan(&date); err != nil {
			return err
		}
		day, err := parseCivilDate(date)
		if err != nil || !rule.contains(day) {
			removed = append(removed, date)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, date := range removed {
		if _, err := tx.ExecContext(ctx, "DELETE FROM weekly_exceptions WHERE rule_id = ? AND date = ?", rule.ID, date); err != nil {
			return err
		}
	}
	return nil
}

func changeOccurrence(ctx context.Context, tx *sql.Tx, action string, exception weeklyException) error {
	rule, err := scanWeeklyRule(tx.QueryRowContext(ctx,
		"SELECT "+weeklyColumns+" FROM weekly_rules WHERE id = ?", exception.RuleID))
	if errors.Is(err, sql.ErrNoRows) {
		return errNoWeeklyRule
	}
	if err != nil {
		return err
	}
	date, err := parseCivilDate(exception.Date)
	if err != nil {
		return err
	}
	if !rule.contains(date) {
		return formError("На эту дату в серии нет свободного окна")
	}
	if action == "restore-occurrence" {
		_, err := tx.ExecContext(ctx, "DELETE FROM weekly_exceptions WHERE rule_id = ? AND date = ?",
			exception.RuleID, exception.Date)
		return err
	}
	var start, end any
	if action == "move-occurrence" {
		start, end = exception.Window.Start.Unix(), exception.Window.End.Unix()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO weekly_exceptions (rule_id, date, start_at, end_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (rule_id, date) DO UPDATE SET start_at = excluded.start_at, end_at = excluded.end_at`,
		exception.RuleID, exception.Date, start, end)
	return err
}
