package main

import "time"

type occupiedMinutes struct {
	Automatic, Pinned int
}

func (m *occupiedMinutes) add(b block, minutes int) {
	if b.PinID != 0 {
		m.Pinned += minutes
	} else {
		m.Automatic += minutes
	}
}

type deficitReason struct {
	occupiedMinutes
	WithoutOtherTasks int
}

// Blocks and outcomes are ordered by start time and deadline respectively.
// Walk the blocks once and count only the part between now and each deadline.
func (p plan) deficitReasons(now time.Time) map[int]deficitReason {
	reasons := make(map[int]deficitReason)
	byTask := make(map[int]occupiedMinutes)
	var occupied occupiedMinutes
	next := 0
	minutesUntil := func(b block, deadline time.Time) int {
		return max(0, int(earlier(b.End, deadline).Sub(later(now, b.Start))/time.Minute))
	}
	for _, row := range p.Outcomes {
		if row.Missing == 0 || row.Overdue {
			continue
		}
		for next < len(p.Blocks) && !p.Blocks[next].End.After(row.Deadline) {
			b := p.Blocks[next]
			minutes := minutesUntil(b, row.Deadline)
			occupied.add(b, minutes)
			own := byTask[b.TaskID]
			own.add(b, minutes)
			byTask[b.TaskID] = own
			next++
		}
		own := byTask[row.ID]
		other := occupiedMinutes{Automatic: occupied.Automatic - own.Automatic, Pinned: occupied.Pinned - own.Pinned}
		if next < len(p.Blocks) && p.Blocks[next].TaskID != row.ID {
			b := p.Blocks[next]
			other.add(b, minutesUntil(b, row.Deadline))
		}
		reasons[row.ID] = deficitReason{
			occupiedMinutes:   other,
			WithoutOtherTasks: max(0, row.Missing-other.Automatic-other.Pinned),
		}
	}
	return reasons
}
