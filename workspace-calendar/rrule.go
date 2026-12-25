package calendar

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ParsedRRule represents a validated RFC 5545 RRULE specification.
type ParsedRRule struct {
	Freq       string       // DAILY | WEEKLY | MONTHLY | YEARLY
	Interval   int          // >= 1
	Count      int          // 0 = unbounded
	Until      *time.Time   // nil = unbounded (stored in UTC if Z, or wall-clock UTC)
	UntilIsUTC bool         // true if UNTIL had explicit Z suffix
	ByDay      []ByDaySpec  // e.g. MO, 1MO, -1FR
	ByMonthDay []int        // 1..31 or -31..-1
	ByMonth    []int        // 1..12
	WeekStart  time.Weekday // default Monday
}

// ByDaySpec encodes an optional ordinal + weekday (e.g., 1MO, -1FR, WE).
type ByDaySpec struct {
	Ordinal int // 0 means every matching weekday in period
	Weekday time.Weekday
}

// ExpandedOccurrence is a single materialized or on-demand expanded instance of a master event.
type ExpandedOccurrence struct {
	EventID       string
	MasterEventID string
	RecurrenceID  *time.Time // local wall-clock time (in UTC container) for recurring instances
	StartWall     time.Time  // local wall-clock time (Location=UTC)
	EndWall       time.Time  // local wall-clock time (Location=UTC)
	StartUTC      time.Time
	EndUTC        time.Time
	IsAllDay      bool
	StartDate     string // YYYY-MM-DD when IsAllDay
	EndDate       string // YYYY-MM-DD (exclusive) when IsAllDay
	Status        string
	Transparency  string
}

var weekdayFromICS = map[string]time.Weekday{
	"SU": time.Sunday,
	"MO": time.Monday,
	"TU": time.Tuesday,
	"WE": time.Wednesday,
	"TH": time.Thursday,
	"FR": time.Friday,
	"SA": time.Saturday,
}

// ParseRRule parses and strictly validates an RFC 5545 RRULE string (with or without leading "RRULE:").
func ParseRRule(raw string) (*ParsedRRule, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	if strings.HasPrefix(strings.ToUpper(s), "RRULE:") {
		s = strings.TrimSpace(s[len("RRULE:"):])
	}
	r := &ParsedRRule{
		Interval:  1,
		WeekStart: time.Monday,
	}
	for _, part := range strings.Split(s, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			return nil, fmt.Errorf("%w: malformed RRULE segment %q", ErrInvalidInput, part)
		}
		key := strings.ToUpper(strings.TrimSpace(kv[0]))
		val := strings.TrimSpace(kv[1])
		switch key {
		case "FREQ":
			f := strings.ToUpper(val)
			switch f {
			case "DAILY", "WEEKLY", "MONTHLY", "YEARLY":
				r.Freq = f
			default:
				return nil, fmt.Errorf("%w: unsupported RRULE FREQ %q (supported: DAILY, WEEKLY, MONTHLY, YEARLY)", ErrInvalidInput, val)
			}
		case "INTERVAL":
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 || n > 1000 {
				return nil, fmt.Errorf("%w: invalid RRULE INTERVAL %q", ErrInvalidInput, val)
			}
			r.Interval = n
		case "COUNT":
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 || n > 10000 {
				return nil, fmt.Errorf("%w: invalid RRULE COUNT %q", ErrInvalidInput, val)
			}
			r.Count = n
		case "UNTIL":
			u, isUTC, err := parseRRuleUntil(val)
			if err != nil {
				return nil, err
			}
			r.Until = &u
			r.UntilIsUTC = isUTC
		case "BYDAY":
			for _, tok := range strings.Split(val, ",") {
				spec, err := parseByDayToken(tok)
				if err != nil {
					return nil, err
				}
				r.ByDay = append(r.ByDay, spec)
			}
		case "BYMONTHDAY":
			for _, tok := range strings.Split(val, ",") {
				d, err := strconv.Atoi(strings.TrimSpace(tok))
				if err != nil || d == 0 || d < -31 || d > 31 {
					return nil, fmt.Errorf("%w: invalid RRULE BYMONTHDAY %q", ErrInvalidInput, tok)
				}
				r.ByMonthDay = append(r.ByMonthDay, d)
			}
		case "BYMONTH":
			for _, tok := range strings.Split(val, ",") {
				m, err := strconv.Atoi(strings.TrimSpace(tok))
				if err != nil || m < 1 || m > 12 {
					return nil, fmt.Errorf("%w: invalid RRULE BYMONTH %q", ErrInvalidInput, tok)
				}
				r.ByMonth = append(r.ByMonth, m)
			}
		case "WKST":
			wd, ok := weekdayFromICS[strings.ToUpper(val)]
			if !ok {
				return nil, fmt.Errorf("%w: invalid RRULE WKST %q", ErrInvalidInput, val)
			}
			r.WeekStart = wd
		default:
			if key == "" || val == "" {
				return nil, fmt.Errorf("%w: malformed RRULE segment %q", ErrInvalidInput, part)
			}
		}
	}
	if r.Freq == "" {
		return nil, fmt.Errorf("%w: RRULE requires FREQ", ErrInvalidInput)
	}
	if r.Count > 0 && r.Until != nil {
		return nil, fmt.Errorf("%w: RRULE cannot specify both COUNT and UNTIL", ErrInvalidInput)
	}
	return r, nil
}

func parseRRuleUntil(val string) (time.Time, bool, error) {
	v := strings.ToUpper(strings.TrimSpace(val))
	if strings.HasSuffix(v, "Z") {
		if t, err := time.Parse("20060102T150405Z", v); err == nil {
			return t.UTC(), true, nil
		}
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			return t.UTC(), true, nil
		}
		return time.Time{}, false, fmt.Errorf("%w: invalid RRULE UNTIL %q", ErrInvalidInput, val)
	}
	for _, layout := range []string{"20060102T150405", "20060102", "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, v); err == nil {
			if layout == "20060102" || layout == "2006-01-02" {
				t = time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 0, time.UTC)
			}
			return t.UTC(), false, nil
		}
	}
	return time.Time{}, false, fmt.Errorf("%w: invalid RRULE UNTIL %q", ErrInvalidInput, val)
}

func parseByDayToken(raw string) (ByDaySpec, error) {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if len(s) < 2 {
		return ByDaySpec{}, fmt.Errorf("%w: invalid BYDAY token %q", ErrInvalidInput, raw)
	}
	wdStr := s[len(s)-2:]
	wd, ok := weekdayFromICS[wdStr]
	if !ok {
		return ByDaySpec{}, fmt.Errorf("%w: invalid BYDAY weekday %q", ErrInvalidInput, raw)
	}
	prefix := s[:len(s)-2]
	ord := 0
	if prefix != "" {
		n, err := strconv.Atoi(prefix)
		if err != nil || n == 0 || n < -53 || n > 53 {
			return ByDaySpec{}, fmt.Errorf("%w: invalid BYDAY ordinal %q", ErrInvalidInput, raw)
		}
		ord = n
	}
	return ByDaySpec{Ordinal: ord, Weekday: wd}, nil
}

// ExpandEventOccurrences expands a standalone or recurring master event into concrete
// occurrences overlapping [windowStart, windowEnd) using DST-safe wall-clock arithmetic
// in startTZ. Overrides keyed by RecurrenceID (formatted LocalTimeLayout) replace the
// corresponding master slot (or suppress it if override.IsCancelled is true).
func ExpandEventOccurrences(
	master Event,
	overrides map[string]Event,
	windowStart time.Time,
	windowEnd time.Time,
	maxOccurrences int,
) ([]ExpandedOccurrence, error) {
	if maxOccurrences <= 0 {
		maxOccurrences = MaxMaterializedOccurrences
	}
	startLoc, _ := LoadLocationSafe(master.StartTZ)
	endLoc, _ := LoadLocationSafe(master.EndTZ)
	if master.IsFloating {
		startLoc = time.UTC
		endLoc = time.UTC
	}

	dtStartWall, ok := parseLocalWall(master.DTStartLocal)
	if !ok {
		dtStartWall = LocalWallFromUTC(master.StartUTC, startLoc)
	}
	dtEndWall, ok := parseLocalWall(master.DTEndLocal)
	if !ok {
		dtEndWall = LocalWallFromUTC(master.EndUTC, endLoc)
	}

	wallDuration := dtEndWall.Sub(dtStartWall)
	if wallDuration <= 0 {
		if master.IsAllDay {
			wallDuration = 24 * time.Hour
		} else {
			wallDuration = master.EndUTC.Sub(master.StartUTC)
			if wallDuration <= 0 {
				wallDuration = time.Hour
			}
		}
	}
	daySpan := 1
	if master.IsAllDay {
		days := int(dtEndWall.Truncate(24*time.Hour).Sub(dtStartWall.Truncate(24*time.Hour)).Hours() / 24)
		if days > 0 {
			daySpan = days
		}
	}

	if strings.TrimSpace(master.RRule) == "" && len(master.RDates) == 0 {
		occ := buildSingleOccurrence(master, dtStartWall, wallDuration, daySpan, startLoc, endLoc, false)
		if occ.EndUTC.After(windowStart) && occ.StartUTC.Before(windowEnd) {
			return []ExpandedOccurrence{occ}, nil
		}
		return nil, nil
	}

	rule, err := ParseRRule(master.RRule)
	if err != nil {
		return nil, err
	}

	exSet := make(map[string]bool, len(master.ExDates))
	for _, ex := range master.ExDates {
		exNorm := normalizeExDateKey(ex, master.IsAllDay)
		if exNorm != "" {
			exSet[exNorm] = true
		}
	}

	candidates := generateWallCandidates(dtStartWall, rule, startLoc, windowEnd, maxOccurrences*4+1000)

	if len(master.RDates) > 0 {
		seen := make(map[string]bool, len(candidates))
		for _, c := range candidates {
			seen[c.Format(LocalTimeLayout)] = true
		}
		for _, rd := range master.RDates {
			if t, ok := parseLocalWall(rd); ok {
				key := t.Format(LocalTimeLayout)
				if !seen[key] {
					seen[key] = true
					candidates = append(candidates, t)
				}
			}
		}
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].Before(candidates[j]) })
	}

	out := make([]ExpandedOccurrence, 0, minInt(len(candidates), maxOccurrences))
	usedOverrides := make(map[string]bool, len(overrides))

	for _, candWall := range candidates {
		recKey := candWall.Format(LocalTimeLayout)
		exKey := recKey
		if master.IsAllDay {
			exKey = candWall.Format(DateOnlyLayout)
		}
		if exSet[recKey] || exSet[exKey] {
			continue
		}

		if ov, hasOv := overrides[recKey]; hasOv {
			usedOverrides[recKey] = true
			if ov.IsCancelled || ov.Status == StatusCancelled {
				continue
			}
			ovStartLoc, _ := LoadLocationSafe(ov.StartTZ)
			ovEndLoc, _ := LoadLocationSafe(ov.EndTZ)
			ovStartWall, okS := parseLocalWall(ov.DTStartLocal)
			if !okS {
				ovStartWall = LocalWallFromUTC(ov.StartUTC, ovStartLoc)
			}
			ovEndWall, okE := parseLocalWall(ov.DTEndLocal)
			if !okE {
				ovEndWall = LocalWallFromUTC(ov.EndUTC, ovEndLoc)
			}
			ovDur := ovEndWall.Sub(ovStartWall)
			if ovDur <= 0 {
				ovDur = wallDuration
			}
			ovDaySpan := daySpan
			if ov.IsAllDay {
				d := int(ovEndWall.Truncate(24*time.Hour).Sub(ovStartWall.Truncate(24*time.Hour)).Hours() / 24)
				if d > 0 {
					ovDaySpan = d
				}
			}
			occ := buildSingleOccurrence(ov, ovStartWall, ovDur, ovDaySpan, ovStartLoc, ovEndLoc, true)
			recCopy := candWall
			occ.EventID = ov.ID
			occ.MasterEventID = master.ID
			occ.RecurrenceID = &recCopy
			if occ.EndUTC.After(windowStart) && occ.StartUTC.Before(windowEnd) {
				out = append(out, occ)
				if len(out) >= maxOccurrences {
					break
				}
			}
			continue
		}

		occ := buildSingleOccurrence(master, candWall, wallDuration, daySpan, startLoc, endLoc, true)
		if occ.EndUTC.After(windowStart) && occ.StartUTC.Before(windowEnd) {
			out = append(out, occ)
			if len(out) >= maxOccurrences {
				break
			}
		}
	}

	// Include any override moved INTO the window whose original recurrence_id was outside the candidate range.
	for recKey, ov := range overrides {
		if usedOverrides[recKey] || ov.IsCancelled || ov.Status == StatusCancelled {
			continue
		}
		ovStartLoc, _ := LoadLocationSafe(ov.StartTZ)
		ovEndLoc, _ := LoadLocationSafe(ov.EndTZ)
		ovStartWall, ok := parseLocalWall(ov.DTStartLocal)
		if !ok {
			ovStartWall = LocalWallFromUTC(ov.StartUTC, ovStartLoc)
		}
		ovEndWall, ok := parseLocalWall(ov.DTEndLocal)
		if !ok {
			ovEndWall = ovStartWall.Add(wallDuration)
		}
		ovDur := ovEndWall.Sub(ovStartWall)
		if ovDur <= 0 {
			ovDur = wallDuration
		}
		ovDaySpan := daySpan
		if ov.IsAllDay {
			d := int(ovEndWall.Truncate(24*time.Hour).Sub(ovStartWall.Truncate(24*time.Hour)).Hours() / 24)
			if d > 0 {
				ovDaySpan = d
			}
		}
		occ := buildSingleOccurrence(ov, ovStartWall, ovDur, ovDaySpan, ovStartLoc, ovEndLoc, true)
		if recT, ok := parseLocalWall(recKey); ok {
			occ.RecurrenceID = &recT
		}
		occ.EventID = ov.ID
		occ.MasterEventID = master.ID
		if occ.EndUTC.After(windowStart) && occ.StartUTC.Before(windowEnd) && len(out) < maxOccurrences {
			out = append(out, occ)
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartUTC.Equal(out[j].StartUTC) {
			return out[i].StartUTC.Before(out[j].StartUTC)
		}
		return out[i].EventID < out[j].EventID
	})

	return out, nil
}

func buildSingleOccurrence(
	ev Event,
	startWall time.Time,
	wallDur time.Duration,
	daySpan int,
	startLoc, endLoc *time.Location,
	recurring bool,
) ExpandedOccurrence {
	var startUTC, endUTC time.Time
	var endWall time.Time
	var startDate, endDate string

	if ev.IsAllDay {
		startDay := time.Date(startWall.Year(), startWall.Month(), startWall.Day(), 0, 0, 0, 0, time.UTC)
		endDay := startDay.AddDate(0, 0, daySpan)
		endWall = endDay
		startDate = startDay.Format(DateOnlyLayout)
		endDate = endDay.Format(DateOnlyLayout)
		startUTC = time.Date(startDay.Year(), startDay.Month(), startDay.Day(), 0, 0, 0, 0, startLoc).UTC()
		endUTC = time.Date(endDay.Year(), endDay.Month(), endDay.Day(), 0, 0, 0, 0, startLoc).UTC()
	} else {
		endWall = startWall.Add(wallDur)
		zStart := ResolveWallClockInLocation(startWall, startLoc)
		zEnd := ResolveWallClockInLocation(endWall, endLoc)
		if !zEnd.After(zStart) {
			zEnd = zStart.Add(wallDur)
		}
		startUTC = zStart.UTC()
		endUTC = zEnd.UTC()
	}

	occ := ExpandedOccurrence{
		EventID:       ev.ID,
		MasterEventID: ev.ID,
		StartWall:     startWall,
		EndWall:       endWall,
		StartUTC:      startUTC,
		EndUTC:        endUTC,
		IsAllDay:      ev.IsAllDay,
		StartDate:     startDate,
		EndDate:       endDate,
		Status:        ev.Status,
		Transparency:  ev.Transparency,
	}
	if ev.MasterEventID != "" {
		occ.MasterEventID = ev.MasterEventID
	}
	if recurring {
		rec := startWall
		occ.RecurrenceID = &rec
	}
	return occ
}

func generateWallCandidates(
	dtStart time.Time,
	rule *ParsedRRule,
	startLoc *time.Location,
	windowEnd time.Time,
	hardCap int,
) []time.Time {
	if rule == nil {
		return []time.Time{dtStart}
	}
	winEndWall := windowEnd.In(startLoc).Add(48 * time.Hour)
	winEndNaive := time.Date(winEndWall.Year(), winEndWall.Month(), winEndWall.Day(), winEndWall.Hour(), winEndWall.Minute(), winEndWall.Second(), 0, time.UTC)

	maxLimit := hardCap
	if rule.Count > 0 && rule.Count < maxLimit {
		maxLimit = rule.Count
	}

	var results []time.Time
	withinUntil := func(wall time.Time) bool {
		if rule.Until == nil {
			return true
		}
		if rule.UntilIsUTC {
			z := ResolveWallClockInLocation(wall, startLoc).UTC()
			return !z.After(*rule.Until)
		}
		return !wall.After(*rule.Until)
	}
	appendIfValid := func(wall time.Time) bool {
		if wall.Before(dtStart) {
			return true
		}
		if !withinUntil(wall) {
			return false
		}
		if wall.After(winEndNaive) {
			return false
		}
		results = append(results, wall)
		if rule.Count > 0 && len(results) >= rule.Count {
			return false
		}
		if len(results) >= maxLimit {
			return false
		}
		return true
	}

	hour, min, sec := dtStart.Hour(), dtStart.Minute(), dtStart.Second()
	monthFilter := make(map[int]bool, len(rule.ByMonth))
	for _, m := range rule.ByMonth {
		monthFilter[m] = true
	}

	const maxIterations = 20000

	switch rule.Freq {
	case "DAILY":
		byDaySet := make(map[time.Weekday]bool, len(rule.ByDay))
		for _, bd := range rule.ByDay {
			byDaySet[bd.Weekday] = true
		}
		cur := dtStart
		for iter := 0; iter < maxIterations; iter++ {
			if cur.After(winEndNaive) || !withinUntil(cur) {
				break
			}
			ok := true
			if len(monthFilter) > 0 && !monthFilter[int(cur.Month())] {
				ok = false
			}
			if ok && len(byDaySet) > 0 && !byDaySet[cur.Weekday()] {
				ok = false
			}
			if ok && !appendIfValid(cur) {
				break
			}
			cur = cur.AddDate(0, 0, rule.Interval)
		}

	case "WEEKLY":
		days := make([]time.Weekday, 0, len(rule.ByDay))
		if len(rule.ByDay) == 0 {
			days = append(days, dtStart.Weekday())
		} else {
			seen := map[time.Weekday]bool{}
			for _, bd := range rule.ByDay {
				if !seen[bd.Weekday] {
					seen[bd.Weekday] = true
					days = append(days, bd.Weekday)
				}
			}
		}
		offset := (int(dtStart.Weekday()) - int(rule.WeekStart) + 7) % 7
		weekAnchor := time.Date(dtStart.Year(), dtStart.Month(), dtStart.Day()-offset, hour, min, sec, 0, time.UTC)

		sort.Slice(days, func(i, j int) bool {
			oi := (int(days[i]) - int(rule.WeekStart) + 7) % 7
			oj := (int(days[j]) - int(rule.WeekStart) + 7) % 7
			return oi < oj
		})

		done := false
		for iter := 0; iter < maxIterations && !done; iter++ {
			if weekAnchor.After(winEndNaive) {
				break
			}
			for _, wd := range days {
				dOff := (int(wd) - int(rule.WeekStart) + 7) % 7
				cand := weekAnchor.AddDate(0, 0, dOff)
				if cand.Before(dtStart) {
					continue
				}
				if len(monthFilter) > 0 && !monthFilter[int(cand.Month())] {
					continue
				}
				if !appendIfValid(cand) {
					done = true
					break
				}
			}
			weekAnchor = weekAnchor.AddDate(0, 0, 7*rule.Interval)
		}

	case "MONTHLY":
		y, m := dtStart.Year(), int(dtStart.Month())
		done := false
		for iter := 0; iter < maxIterations && !done; iter++ {
			monthStart := time.Date(y, time.Month(m), 1, hour, min, sec, 0, time.UTC)
			if monthStart.After(winEndNaive) {
				break
			}
			if len(monthFilter) == 0 || monthFilter[m] {
				cands := monthlyCandidates(y, time.Month(m), dtStart.Day(), hour, min, sec, rule)
				for _, cand := range cands {
					if cand.Before(dtStart) {
						continue
					}
					if !appendIfValid(cand) {
						done = true
						break
					}
				}
			}
			totalMonths := (y*12 + (m - 1)) + rule.Interval
			y = totalMonths / 12
			m = (totalMonths % 12) + 1
		}

	case "YEARLY":
		y := dtStart.Year()
		months := rule.ByMonth
		if len(months) == 0 {
			months = []int{int(dtStart.Month())}
		} else {
			sort.Ints(months)
		}
		done := false
		for iter := 0; iter < maxIterations && !done; iter++ {
			yearStart := time.Date(y, 1, 1, hour, min, sec, 0, time.UTC)
			if yearStart.After(winEndNaive) {
				break
			}
			for _, m := range months {
				cands := monthlyCandidates(y, time.Month(m), dtStart.Day(), hour, min, sec, rule)
				for _, cand := range cands {
					if cand.Before(dtStart) {
						continue
					}
					if !appendIfValid(cand) {
						done = true
						break
					}
				}
				if done {
					break
				}
			}
			y += rule.Interval
		}
	}

	return results
}

func monthlyCandidates(year int, month time.Month, anchorDay, hour, min, sec int, rule *ParsedRRule) []time.Time {
	dim := daysInMonth(year, month)
	daySet := make(map[int]bool)

	switch {
	case len(rule.ByDay) > 0:
		for _, spec := range rule.ByDay {
			matching := make([]int, 0, 5)
			for d := 1; d <= dim; d++ {
				if time.Date(year, month, d, 0, 0, 0, 0, time.UTC).Weekday() == spec.Weekday {
					matching = append(matching, d)
				}
			}
			if spec.Ordinal == 0 {
				for _, d := range matching {
					daySet[d] = true
				}
			} else if spec.Ordinal > 0 && spec.Ordinal <= len(matching) {
				daySet[matching[spec.Ordinal-1]] = true
			} else if spec.Ordinal < 0 && -spec.Ordinal <= len(matching) {
				daySet[matching[len(matching)+spec.Ordinal]] = true
			}
		}
	case len(rule.ByMonthDay) > 0:
		for _, md := range rule.ByMonthDay {
			d := md
			if d < 0 {
				d = dim + 1 + d
			}
			if d >= 1 && d <= dim {
				daySet[d] = true
			}
		}
	default:
		if anchorDay >= 1 && anchorDay <= dim {
			daySet[anchorDay] = true
		}
	}

	days := make([]int, 0, len(daySet))
	for d := range daySet {
		days = append(days, d)
	}
	sort.Ints(days)

	out := make([]time.Time, 0, len(days))
	for _, d := range days {
		out = append(out, time.Date(year, month, d, hour, min, sec, 0, time.UTC))
	}
	return out
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func normalizeExDateKey(raw string, isAllDay bool) string {
	t, ok := parseLocalWall(raw)
	if !ok {
		return ""
	}
	if isAllDay {
		return t.Format(DateOnlyLayout)
	}
	return t.Format(LocalTimeLayout)
}

func parseLocalWall(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		LocalTimeLayout,
		"2006-01-02 15:04:05",
		time.RFC3339Nano,
		DateOnlyLayout,
		"20060102T150405",
		"20060102T150405Z",
		"20060102",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC), true
		}
	}
	return time.Time{}, false
}

// AddUntilToRRule returns rrule with UNTIL set to cutoffUTC (removing any conflicting COUNT).
func AddUntilToRRule(rrule string, cutoffUTC time.Time) string {
	s := strings.TrimSpace(rrule)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToUpper(s), "RRULE:") {
		s = strings.TrimSpace(s[len("RRULE:"):])
	}
	parts := make([]string, 0, 6)
	for _, seg := range strings.Split(s, ";") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		upper := strings.ToUpper(seg)
		if strings.HasPrefix(upper, "UNTIL=") || strings.HasPrefix(upper, "COUNT=") {
			continue
		}
		parts = append(parts, seg)
	}
	parts = append(parts, "UNTIL="+cutoffUTC.UTC().Format("20060102T150405Z"))
	return strings.Join(parts, ";")
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
