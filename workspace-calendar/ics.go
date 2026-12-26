package calendar

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ParsedICSEvent is an intermediate RFC 5545 VEVENT decoded from an .ics payload.
type ParsedICSEvent struct {
	UID             string
	RecurrenceID    string
	Sequence        int
	Title           string
	Description     string
	Location        string
	ConferenceURL   string
	IsAllDay        bool
	IsFloating      bool
	Start           string
	End             string
	StartTZ         string
	EndTZ           string
	RRule           string
	ExDates         []string
	RDates          []string
	Status          string
	Transparency    string
	Attendees       []Attendee
	ReminderMinutes []int
	ICalExtra       map[string]any
}

// ParseICS parses a standard RFC 5545 / RFC 7986 VCALENDAR payload into VEVENT structures.
// Enforces payload size and event count limits and sanitizes untrusted text fields.
func ParseICS(raw string, defaultTZ string, trustLevel string) ([]ParsedICSEvent, []string, error) {
	if len(raw) > MaxICSPayloadBytes {
		return nil, nil, fmt.Errorf("%w: ICS payload exceeds %d bytes", ErrPayloadTooLarge, MaxICSPayloadBytes)
	}
	if strings.TrimSpace(raw) == "" {
		return nil, nil, fmt.Errorf("%w: empty ICS content", ErrInvalidInput)
	}
	if defaultTZ == "" {
		defaultTZ = "UTC"
	}
	untrusted := trustLevel != TrustInternal

	lines := unfoldICSLines(raw)
	var events []ParsedICSEvent
	var warnings []string

	inEvent := false
	inAlarm := false
	var cur *ParsedICSEvent
	var curDuration string

	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		upper := strings.ToUpper(line)
		switch upper {
		case "BEGIN:VEVENT":
			inEvent = true
			inAlarm = false
			curDuration = ""
			cur = &ParsedICSEvent{
				Status:       StatusConfirmed,
				Transparency: TransparencyOpaque,
				ICalExtra:    map[string]any{},
			}
			continue
		case "END:VEVENT":
			if inEvent && cur != nil {
				if len(events) >= MaxICSEventsPerImport {
					warnings = append(warnings, fmt.Sprintf("truncated import at %d events", MaxICSEventsPerImport))
					inEvent = false
					cur = nil
					break
				}
				if finalizeParsedICSEvent(cur, curDuration, defaultTZ, untrusted, &warnings) {
					events = append(events, *cur)
				}
			}
			inEvent = false
			inAlarm = false
			cur = nil
			curDuration = ""
			continue
		case "BEGIN:VALARM":
			if inEvent {
				inAlarm = true
			}
			continue
		case "END:VALARM":
			inAlarm = false
			continue
		}

		if !inEvent || cur == nil {
			continue
		}

		propName, params, val, ok := parseICSPropertyLine(line)
		if !ok {
			continue
		}

		if inAlarm {
			if propName == "TRIGGER" {
				if mins, ok := parseICSTriggerMinutes(val); ok {
					cur.ReminderMinutes = append(cur.ReminderMinutes, mins)
				}
			}
			continue
		}

		switch propName {
		case "UID":
			cur.UID = strings.TrimSpace(val)
		case "SEQUENCE":
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n >= 0 {
				cur.Sequence = n
			}
		case "SUMMARY":
			cur.Title = unescapeICSText(val)
		case "DESCRIPTION":
			cur.Description = unescapeICSText(val)
		case "LOCATION":
			cur.Location = unescapeICSText(val)
		case "CONFERENCE":
			cur.ConferenceURL = strings.TrimSpace(val)
		case "URL":
			if cur.ConferenceURL == "" {
				cur.ConferenceURL = strings.TrimSpace(val)
			} else {
				cur.ICalExtra["URL"] = strings.TrimSpace(val)
			}
		case "DTSTART":
			ts, tz, allDay, floating, err := parseICSDateValue(val, params, defaultTZ)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("UID %s invalid DTSTART: %v", cur.UID, err))
			} else {
				cur.Start = ts
				cur.StartTZ = tz
				cur.IsAllDay = allDay
				cur.IsFloating = floating
			}
		case "DTEND":
			ts, tz, _, _, err := parseICSDateValue(val, params, defaultTZ)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("UID %s invalid DTEND: %v", cur.UID, err))
			} else {
				cur.End = ts
				cur.EndTZ = tz
			}
		case "DURATION":
			curDuration = strings.TrimSpace(val)
		case "RECURRENCE-ID":
			ts, _, _, _, err := parseICSDateValue(val, params, defaultTZ)
			if err == nil {
				cur.RecurrenceID = ts
			}
		case "RRULE":
			cur.RRule = strings.TrimSpace(val)
		case "EXDATE":
			for _, item := range strings.Split(val, ",") {
				if ts, _, _, _, err := parseICSDateValue(item, params, defaultTZ); err == nil {
					cur.ExDates = append(cur.ExDates, ts)
				}
			}
		case "RDATE":
			for _, item := range strings.Split(val, ",") {
				if ts, _, _, _, err := parseICSDateValue(item, params, defaultTZ); err == nil {
					cur.RDates = append(cur.RDates, ts)
				}
			}
		case "STATUS":
			switch strings.ToLower(strings.TrimSpace(val)) {
			case StatusConfirmed, StatusTentative, StatusCancelled:
				cur.Status = strings.ToLower(strings.TrimSpace(val))
			}
		case "TRANSP":
			if strings.EqualFold(strings.TrimSpace(val), "TRANSPARENT") {
				cur.Transparency = TransparencyTransparent
			} else {
				cur.Transparency = TransparencyOpaque
			}
		case "ATTENDEE":
			att := parseICSAttendee(val, params, untrusted)
			if att.Email != "" {
				cur.Attendees = append(cur.Attendees, att)
			}
		case "DTSTAMP", "CREATED", "LAST-MODIFIED":
			// Standard audit timestamps managed by workspace-calendar
		default:
			if propName != "" {
				cur.ICalExtra[propName] = unescapeICSText(val)
			}
		}
	}

	return events, warnings, nil
}

func finalizeParsedICSEvent(ev *ParsedICSEvent, durStr, defaultTZ string, untrusted bool, warnings *[]string) bool {
	if ev.Start == "" {
		*warnings = append(*warnings, fmt.Sprintf("skipped VEVENT %q missing DTSTART", ev.UID))
		return false
	}
	if untrusted {
		origTitle, origDesc, origLoc := ev.Title, ev.Description, ev.Location
		ev.Title = SanitizeUntrustedText(ev.Title)
		ev.Description = SanitizeUntrustedText(ev.Description)
		ev.Location = SanitizeUntrustedText(ev.Location)
		if ev.Title != strings.TrimSpace(origTitle) || ev.Description != strings.TrimSpace(origDesc) || ev.Location != strings.TrimSpace(origLoc) {
			*warnings = append(*warnings, fmt.Sprintf("sanitized hidden HTML or invisible characters in event %q", ev.UID))
		}
		if len(ev.ICalExtra) > 0 {
			extraSanitized := false
			for k, rawVal := range ev.ICalExtra {
				sVal := fmt.Sprint(rawVal)
				cleanVal := SanitizeUntrustedText(sVal)
				if cleanVal != strings.TrimSpace(sVal) {
					extraSanitized = true
				}
				ev.ICalExtra[k] = cleanVal
			}
			if extraSanitized {
				*warnings = append(*warnings, fmt.Sprintf("sanitized hidden HTML or invisible characters in X-* properties of event %q", ev.UID))
			}
		}
	}
	if ev.ConferenceURL != "" {
		if safeConf, err := ValidateConferenceURL(ev.ConferenceURL); err == nil {
			ev.ConferenceURL = safeConf
		} else if untrusted {
			*warnings = append(*warnings, fmt.Sprintf("dropped unsafe conference_url in event %q", ev.UID))
			ev.ConferenceURL = ""
		}
	}
	if strings.TrimSpace(ev.Title) == "" {
		ev.Title = "(Untitled Event)"
	}
	if ev.StartTZ == "" {
		ev.StartTZ = defaultTZ
	}
	if ev.EndTZ == "" {
		ev.EndTZ = ev.StartTZ
	}
	if ev.End == "" {
		if ev.IsAllDay {
			if d, err := time.Parse(DateOnlyLayout, ev.Start); err == nil {
				days := 1
				if durStr != "" {
					if dDur, ok := parseICSDuration(durStr); ok && dDur >= 24*time.Hour {
						days = int(dDur / (24 * time.Hour))
					}
				}
				ev.End = d.AddDate(0, 0, days).Format(DateOnlyLayout)
			}
		} else {
			dur := time.Hour
			if durStr != "" {
				if parsed, ok := parseICSDuration(durStr); ok && parsed > 0 {
					dur = parsed
				}
			}
			if st, ok := parseLocalWall(ev.Start); ok {
				ev.End = st.Add(dur).Format(LocalTimeLayout)
			}
		}
	}
	if len(ev.ReminderMinutes) == 0 {
		ev.ReminderMinutes = []int{15}
	}
	return true
}

func unfoldICSLines(raw string) []string {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	rawLines := strings.Split(normalized, "\n")
	out := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		if len(line) > 0 && (line[0] == ' ' || line[0] == '\t') {
			if len(out) > 0 {
				out[len(out)-1] += line[1:]
				continue
			}
		}
		out = append(out, line)
	}
	return out
}

func parseICSPropertyLine(line string) (name string, params map[string]string, value string, ok bool) {
	inQuotes := false
	colonIdx := -1
	for i := 0; i < len(line); i++ {
		if line[i] == '"' {
			inQuotes = !inQuotes
		} else if line[i] == ':' && !inQuotes {
			colonIdx = i
			break
		}
	}
	if colonIdx <= 0 {
		return "", nil, "", false
	}
	left := line[:colonIdx]
	value = line[colonIdx+1:]
	params = map[string]string{}

	parts := splitOutsideQuotes(left, ';')
	name = strings.ToUpper(strings.TrimSpace(parts[0]))
	for _, p := range parts[1:] {
		eq := strings.IndexByte(p, '=')
		if eq <= 0 {
			continue
		}
		k := strings.ToUpper(strings.TrimSpace(p[:eq]))
		v := strings.Trim(strings.TrimSpace(p[eq+1:]), "\"")
		params[k] = v
	}
	return name, params, value, true
}

func splitOutsideQuotes(s string, sep byte) []string {
	var parts []string
	inQuotes := false
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '"' {
			inQuotes = !inQuotes
		} else if s[i] == sep && !inQuotes {
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	parts = append(parts, s[start:])
	return parts
}

func parseICSDateValue(raw string, params map[string]string, defaultTZ string) (formatted, tz string, allDay, floating bool, err error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", "", false, false, fmt.Errorf("empty date value")
	}
	tz = strings.TrimSpace(params["TZID"])
	if strings.EqualFold(params["VALUE"], "DATE") || len(v) == 8 {
		d, e := time.Parse("20060102", v)
		if e != nil {
			d, e = time.Parse(DateOnlyLayout, v)
		}
		if e != nil {
			return "", "", false, false, fmt.Errorf("invalid DATE %q", raw)
		}
		if tz == "" {
			tz = defaultTZ
		}
		return d.Format(DateOnlyLayout), tz, true, false, nil
	}
	if strings.HasSuffix(strings.ToUpper(v), "Z") {
		t, e := time.Parse("20060102T150405Z", strings.ToUpper(v))
		if e != nil {
			t, e = time.Parse(time.RFC3339, v)
		}
		if e != nil {
			return "", "", false, false, fmt.Errorf("invalid UTC DATE-TIME %q", raw)
		}
		return t.UTC().Format(time.RFC3339), "UTC", false, false, nil
	}
	t, e := time.Parse("20060102T150405", strings.ToUpper(v))
	if e != nil {
		t, e = time.Parse(LocalTimeLayout, v)
	}
	if e != nil {
		return "", "", false, false, fmt.Errorf("invalid DATE-TIME %q", raw)
	}
	if tz == "" {
		return t.Format(LocalTimeLayout), defaultTZ, false, true, nil
	}
	if _, resolved, errTZ := ValidateTimezone(tz); errTZ == nil {
		tz = resolved
	} else {
		tz = defaultTZ
	}
	return t.Format(LocalTimeLayout), tz, false, false, nil
}

func parseICSAttendee(val string, params map[string]string, untrusted bool) Attendee {
	email := strings.TrimSpace(val)
	if len(email) >= 7 && strings.EqualFold(email[:7], "mailto:") {
		email = strings.TrimSpace(email[7:])
	}
	name := params["CN"]
	if untrusted {
		email = SanitizeUntrustedText(email)
		name = SanitizeUntrustedText(name)
	}
	email = sanitizeICSSingleLine(email)
	name = sanitizeICSSingleLine(name)
	status := strings.ToLower(strings.TrimSpace(params["PARTSTAT"]))
	switch status {
	case "needs-action", "accepted", "declined", "tentative":
	default:
		status = "needs-action"
	}
	role := strings.ToLower(strings.TrimSpace(params["ROLE"]))
	switch role {
	case "chair", "req-participant", "opt-participant":
	default:
		role = "req-participant"
	}
	return Attendee{
		Email:      email,
		Name:       name,
		Status:     status,
		Role:       role,
		IsExternal: untrusted,
	}
}

func parseICSTriggerMinutes(raw string) (int, bool) {
	s := strings.ToUpper(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "-")
	d, ok := parseICSDuration(s)
	if !ok {
		return 0, false
	}
	mins := int(d.Minutes())
	if mins < 0 || mins > 43200 {
		return 0, false
	}
	return mins, true
}

func parseICSDuration(raw string) (time.Duration, bool) {
	s := strings.ToUpper(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "+")
	if !strings.HasPrefix(s, "P") {
		return 0, false
	}
	s = s[1:]
	var total time.Duration
	inTime := false
	var numBuf strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == 'T' {
			inTime = true
			continue
		}
		if ch >= '0' && ch <= '9' {
			numBuf.WriteByte(ch)
			continue
		}
		n, err := strconv.Atoi(numBuf.String())
		numBuf.Reset()
		if err != nil {
			return 0, false
		}
		switch ch {
		case 'W':
			total += time.Duration(n) * 7 * 24 * time.Hour
		case 'D':
			total += time.Duration(n) * 24 * time.Hour
		case 'H':
			if !inTime {
				return 0, false
			}
			total += time.Duration(n) * time.Hour
		case 'M':
			if !inTime {
				return 0, false
			}
			total += time.Duration(n) * time.Minute
		case 'S':
			if !inTime {
				return 0, false
			}
			total += time.Duration(n) * time.Second
		default:
			return 0, false
		}
	}
	return total, total > 0
}

func unescapeICSText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case 'n', 'N':
				b.WriteByte('\n')
				i++
				continue
			case '\\', ',', ';':
				b.WriteByte(s[i+1])
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func escapeICSText(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `;`, `\;`)
	s = strings.ReplaceAll(s, `,`, `\,`)
	s = strings.ReplaceAll(s, "\r\n", `\n`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	s = strings.ReplaceAll(s, "\r", `\n`)
	return s
}

func sanitizeICSSingleLine(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	s = strings.ReplaceAll(s, "\x00", "")
	return strings.TrimSpace(s)
}

// SerializeICS renders a calendar and its events into RFC 5545 / RFC 7986 compliant iCalendar text.
func SerializeICS(cal Calendar, events []Event) string {
	return SerializeICSAt(cal, events, time.Now().UTC())
}

// SerializeICSAt renders a calendar and its events with an explicit DTSTAMP clock.
func SerializeICSAt(cal Calendar, events []Event, now time.Time) string {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var lines []string
	lines = append(lines,
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"PRODID:-//FDBase//Workspace Calendar 0.9.1//EN",
		"CALSCALE:GREGORIAN",
		"X-WR-CALNAME:"+escapeICSText(cal.Name),
	)
	if tz := sanitizeICSSingleLine(cal.Timezone); tz != "" {
		lines = append(lines, "X-WR-TIMEZONE:"+tz)
	}

	nowStamp := now.UTC().Format("20060102T150405Z")
	for _, ev := range events {
		lines = append(lines, "BEGIN:VEVENT")
		uid := sanitizeICSSingleLine(ev.ICalUID)
		if uid == "" {
			uid = sanitizeICSSingleLine(ev.ID) + "@workspace.fdbase.local"
		}
		lines = append(lines, "UID:"+uid)
		lines = append(lines, "DTSTAMP:"+nowStamp)
		lines = append(lines, fmt.Sprintf("SEQUENCE:%d", ev.Sequence))

		startTZ := sanitizeICSSingleLine(ev.StartTZ)
		endTZ := sanitizeICSSingleLine(ev.EndTZ)
		if endTZ == "" {
			endTZ = startTZ
		}

		if ev.RecurrenceID != "" {
			if recT, ok := parseLocalWall(ev.RecurrenceID); ok {
				if ev.IsAllDay {
					lines = append(lines, "RECURRENCE-ID;VALUE=DATE:"+recT.Format("20060102"))
				} else if startTZ == "" || startTZ == "UTC" {
					lines = append(lines, "RECURRENCE-ID:"+recT.Format("20060102T150405Z"))
				} else {
					lines = append(lines, fmt.Sprintf("RECURRENCE-ID;TZID=%s:%s", startTZ, recT.Format("20060102T150405")))
				}
			}
		}

		if ev.IsAllDay {
			sd := strings.ReplaceAll(sanitizeICSSingleLine(ev.StartDate), "-", "")
			ed := strings.ReplaceAll(sanitizeICSSingleLine(ev.EndDate), "-", "")
			if sd == "" {
				sd = ev.StartUTC.UTC().Format("20060102")
			}
			if ed == "" {
				ed = ev.EndUTC.UTC().Format("20060102")
			}
			lines = append(lines, "DTSTART;VALUE=DATE:"+sd)
			lines = append(lines, "DTEND;VALUE=DATE:"+ed)
		} else {
			stLoc, _ := LoadLocationSafe(startTZ)
			etLoc, _ := LoadLocationSafe(endTZ)
			stWall, okS := parseLocalWall(ev.DTStartLocal)
			etWall, okE := parseLocalWall(ev.DTEndLocal)
			if !okS {
				stWall = LocalWallFromUTC(ev.StartUTC, stLoc)
			}
			if !okE {
				etWall = LocalWallFromUTC(ev.EndUTC, etLoc)
			}
			if ev.IsFloating {
				lines = append(lines, "DTSTART:"+stWall.Format("20060102T150405"))
				lines = append(lines, "DTEND:"+etWall.Format("20060102T150405"))
			} else if startTZ == "" || startTZ == "UTC" {
				lines = append(lines, "DTSTART:"+ev.StartUTC.UTC().Format("20060102T150405Z"))
				lines = append(lines, "DTEND:"+ev.EndUTC.UTC().Format("20060102T150405Z"))
			} else {
				lines = append(lines, fmt.Sprintf("DTSTART;TZID=%s:%s", startTZ, stWall.Format("20060102T150405")))
				lines = append(lines, fmt.Sprintf("DTEND;TZID=%s:%s", endTZ, etWall.Format("20060102T150405")))
			}
		}

		lines = append(lines, "SUMMARY:"+escapeICSText(ev.Title))
		if ev.Description != "" {
			lines = append(lines, "DESCRIPTION:"+escapeICSText(ev.Description))
		}
		if ev.Location != "" {
			lines = append(lines, "LOCATION:"+escapeICSText(ev.Location))
		}
		if confURL, err := ValidateConferenceURL(ev.ConferenceURL); err == nil && confURL != "" {
			lines = append(lines, "CONFERENCE;VALUE=URI:"+confURL)
		}
		if rr := sanitizeICSSingleLine(strings.TrimPrefix(strings.TrimSpace(ev.RRule), "RRULE:")); rr != "" {
			lines = append(lines, "RRULE:"+rr)
		}
		for _, ex := range ev.ExDates {
			if exT, ok := parseLocalWall(ex); ok {
				if ev.IsAllDay {
					lines = append(lines, "EXDATE;VALUE=DATE:"+exT.Format("20060102"))
				} else if startTZ == "" || startTZ == "UTC" {
					lines = append(lines, "EXDATE:"+exT.Format("20060102T150405Z"))
				} else {
					lines = append(lines, fmt.Sprintf("EXDATE;TZID=%s:%s", startTZ, exT.Format("20060102T150405")))
				}
			}
		}
		if st := sanitizeICSSingleLine(ev.Status); st != "" {
			lines = append(lines, "STATUS:"+strings.ToUpper(st))
		}
		if ev.Transparency == TransparencyTransparent {
			lines = append(lines, "TRANSP:TRANSPARENT")
		} else {
			lines = append(lines, "TRANSP:OPAQUE")
		}
		for _, att := range ev.Attendees {
			email := sanitizeICSSingleLine(att.Email)
			if email == "" {
				continue
			}
			var p []string
			if name := sanitizeICSSingleLine(strings.ReplaceAll(att.Name, `"`, "")); name != "" {
				p = append(p, fmt.Sprintf(`CN="%s"`, name))
			}
			if role := sanitizeICSSingleLine(att.Role); role != "" {
				p = append(p, "ROLE="+strings.ToUpper(role))
			}
			if partstat := sanitizeICSSingleLine(att.Status); partstat != "" {
				p = append(p, "PARTSTAT="+strings.ToUpper(partstat))
			}
			paramStr := ""
			if len(p) > 0 {
				paramStr = ";" + strings.Join(p, ";")
			}
			lines = append(lines, fmt.Sprintf("ATTENDEE%s:mailto:%s", paramStr, email))
		}
		for _, mins := range ev.ReminderMinutes {
			if mins >= 0 {
				lines = append(lines,
					"BEGIN:VALARM",
					"ACTION:DISPLAY",
					fmt.Sprintf("TRIGGER:-PT%dM", mins),
					"DESCRIPTION:Reminder",
					"END:VALARM",
				)
			}
		}
		if len(ev.ICalExtra) > 0 {
			keys := make([]string, 0, len(ev.ICalExtra))
			for k := range ev.ICalExtra {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				vStr := strings.TrimSpace(fmt.Sprint(ev.ICalExtra[k]))
				if vStr != "" && isValidICSPropName(k) {
					lines = append(lines, strings.ToUpper(k)+":"+escapeICSText(vStr))
				}
			}
		}
		lines = append(lines, "END:VEVENT")
	}

	lines = append(lines, "END:VCALENDAR")

	var out strings.Builder
	for _, l := range lines {
		out.WriteString(foldICSLine(l))
		out.WriteString("\r\n")
	}
	return out.String()
}

func isValidICSPropName(k string) bool {
	if k == "" {
		return false
	}
	for _, r := range k {
		if !((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-') {
			return false
		}
	}
	return true
}

func foldICSLine(line string) string {
	if len(line) <= 75 {
		return line
	}
	var b strings.Builder
	curBytes := 0
	const limit = 75
	for _, r := range line {
		rl := len(string(r))
		if curBytes+rl > limit {
			b.WriteString("\r\n ")
			curBytes = 1
		}
		b.WriteRune(r)
		curBytes += rl
	}
	return b.String()
}
