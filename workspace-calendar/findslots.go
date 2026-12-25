package calendar

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MergeBusyIntervals sorts and merges overlapping or adjacent busy intervals.
func MergeBusyIntervals(intervals []BusyInterval) []BusyInterval {
	if len(intervals) == 0 {
		return []BusyInterval{}
	}
	cp := make([]BusyInterval, 0, len(intervals))
	for _, iv := range intervals {
		if iv.EndUTC.After(iv.StartUTC) {
			cp = append(cp, BusyInterval{StartUTC: iv.StartUTC.UTC(), EndUTC: iv.EndUTC.UTC()})
		}
	}
	if len(cp) == 0 {
		return []BusyInterval{}
	}
	sort.Slice(cp, func(i, j int) bool {
		if !cp[i].StartUTC.Equal(cp[j].StartUTC) {
			return cp[i].StartUTC.Before(cp[j].StartUTC)
		}
		return cp[i].EndUTC.Before(cp[j].EndUTC)
	})
	merged := make([]BusyInterval, 0, len(cp))
	cur := cp[0]
	for _, iv := range cp[1:] {
		if !iv.StartUTC.After(cur.EndUTC) {
			if iv.EndUTC.After(cur.EndUTC) {
				cur.EndUTC = iv.EndUTC
			}
		} else {
			merged = append(merged, cur)
			cur = iv
		}
	}
	merged = append(merged, cur)
	return merged
}

// ParseHHMM parses "HH:MM" into hours and minutes.
func ParseHHMM(raw string) (int, int, error) {
	s := strings.TrimSpace(raw)
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("%w: invalid time-of-day %q (expected HH:MM)", ErrInvalidInput, raw)
	}
	h, errH := strconv.Atoi(parts[0])
	m, errM := strconv.Atoi(parts[1])
	if errH != nil || errM != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, fmt.Errorf("%w: invalid time-of-day %q (expected 00:00..23:59)", ErrInvalidInput, raw)
	}
	return h, m, nil
}

// ComputeAvailableSlots deterministically finds free slots of durationMinutes inside [winStart, winEnd)
// constrained by daily working hours in tzName and optional weekdaysOnly filter, subtracting busy intervals.
func ComputeAvailableSlots(
	winStart, winEnd time.Time,
	durationMinutes int,
	tzName string,
	workdayStart, workdayEnd string,
	weekdaysOnly bool,
	maxResults int,
	busy []BusyInterval,
) ([]AvailableSlot, error) {
	if !winEnd.After(winStart) {
		return nil, fmt.Errorf("%w: end must be after start", ErrInvalidInput)
	}
	if durationMinutes < 5 || durationMinutes > 1440 {
		return nil, fmt.Errorf("%w: duration_minutes must be between 5 and 1440", ErrInvalidInput)
	}
	if winEnd.Sub(winStart) > MaxWindowDays*24*time.Hour {
		return nil, fmt.Errorf("%w: search window exceeds %d days", ErrInvalidInput, MaxWindowDays)
	}
	loc, resolvedTZ, err := ValidateTimezone(tzName)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(workdayStart) == "" {
		workdayStart = "09:00"
	}
	if strings.TrimSpace(workdayEnd) == "" {
		workdayEnd = "18:00"
	}
	sh, sm, err := ParseHHMM(workdayStart)
	if err != nil {
		return nil, err
	}
	eh, em, err := ParseHHMM(workdayEnd)
	if err != nil {
		return nil, err
	}
	if eh*60+em <= sh*60+sm {
		return nil, fmt.Errorf("%w: workday_end must be after workday_start", ErrInvalidInput)
	}
	if maxResults <= 0 {
		maxResults = 10
	}
	if maxResults > 50 {
		maxResults = 50
	}

	mergedBusy := MergeBusyIntervals(busy)
	dur := time.Duration(durationMinutes) * time.Minute

	startLocal := winStart.In(loc)
	endLocal := winEnd.In(loc)
	curDay := time.Date(startLocal.Year(), startLocal.Month(), startLocal.Day(), 0, 0, 0, 0, loc)
	lastDay := time.Date(endLocal.Year(), endLocal.Month(), endLocal.Day(), 0, 0, 0, 0, loc)

	slots := make([]AvailableSlot, 0, maxResults)

	for !curDay.After(lastDay) && len(slots) < maxResults {
		wd := curDay.Weekday()
		if !weekdaysOnly || (wd != time.Saturday && wd != time.Sunday) {
			dayStart := time.Date(curDay.Year(), curDay.Month(), curDay.Day(), sh, sm, 0, 0, loc).UTC()
			dayEnd := time.Date(curDay.Year(), curDay.Month(), curDay.Day(), eh, em, 0, 0, loc).UTC()
			if dayStart.Before(winStart.UTC()) {
				dayStart = winStart.UTC()
			}
			if dayEnd.After(winEnd.UTC()) {
				dayEnd = winEnd.UTC()
			}

			if dayEnd.Sub(dayStart) >= dur {
				freeWindows := subtractBusy(dayStart, dayEnd, mergedBusy)
				for _, fw := range freeWindows {
					cursor := fw.StartUTC
					for !cursor.Add(dur).After(fw.EndUTC) && len(slots) < maxResults {
						slotEnd := cursor.Add(dur)
						sl := cursor.In(loc)
						el := slotEnd.In(loc)
						slots = append(slots, AvailableSlot{
							StartUTC:   cursor,
							EndUTC:     slotEnd,
							StartLocal: sl.Format(time.RFC3339),
							EndLocal:   el.Format(time.RFC3339),
							Timezone:   resolvedTZ,
							Weekday:    sl.Weekday().String(),
						})
						cursor = slotEnd
					}
					if len(slots) >= maxResults {
						break
					}
				}
			}
		}
		curDay = curDay.AddDate(0, 0, 1)
	}

	return slots, nil
}

func subtractBusy(winStart, winEnd time.Time, mergedBusy []BusyInterval) []BusyInterval {
	if !winEnd.After(winStart) {
		return nil
	}
	var out []BusyInterval
	cursor := winStart
	for _, b := range mergedBusy {
		if !b.EndUTC.After(cursor) {
			continue
		}
		if !b.StartUTC.Before(winEnd) {
			break
		}
		if b.StartUTC.After(cursor) {
			out = append(out, BusyInterval{StartUTC: cursor, EndUTC: b.StartUTC})
		}
		if b.EndUTC.After(cursor) {
			cursor = b.EndUTC
		}
		if !cursor.Before(winEnd) {
			break
		}
	}
	if cursor.Before(winEnd) {
		out = append(out, BusyInterval{StartUTC: cursor, EndUTC: winEnd})
	}
	return out
}
