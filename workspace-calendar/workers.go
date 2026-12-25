package calendar

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
	"github.com/fdbase/workspace-suite/pkg/suitekit"
)

// DispatchUpcomingReminders claims due event reminders idempotently and emits
// `fdb.calendar.event.upcoming` CloudEvents (plus optional Config.OnReminder hook).
func (p *Plugin) DispatchUpcomingReminders(ctx context.Context, now time.Time, limit int) (int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	claimed, err := p.store.ClaimDueReminders(ctx, now, limit)
	if err != nil {
		return 0, err
	}
	for _, rem := range claimed {
		uri := EventURI(rem.SpaceSlug, rem.EventID)
		payload, _ := json.Marshal(map[string]any{
			"event_id":       rem.EventID,
			"calendar_id":    rem.CalendarID,
			"recurrence_id":  rem.RecurrenceID,
			"lead_minutes":   rem.LeadMinutes,
			"title":          rem.Title,
			"location":       rem.Location,
			"conference_url": rem.ConferenceURL,
			"start":          BuildTimeFourTuple(rem.OccurrenceStartUTC, rem.StartTZ),
			"end":            BuildTimeFourTuple(rem.OccurrenceEndUTC, rem.StartTZ),
			"linked_uris":    rem.LinkedURIs,
			"trust_level":    rem.TrustLevel,
		})
		if p.cfg.OnReminder != nil {
			p.cfg.OnReminder(ctx, rem)
		}
		p.publishDomainEvent(ctx, extsdk.EventPublishRequest{
			ID:         suitekit.NewUUID(),
			Type:       EventUpcoming,
			OrgID:      rem.OrgID,
			SpaceID:    rem.SpaceID,
			SubjectURI: uri,
			Data:       payload,
		})
	}
	return len(claimed), nil
}

// ProcessSyncOutbox drains due calendar_sync_outbox items via Config.SyncHandler (or marks local-only
// items done cleanly), recording retries and exponential backoff on handler errors.
func (p *Plugin) ProcessSyncOutbox(ctx context.Context, now time.Time, limit int) (int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	batch, err := p.store.ClaimSyncOutboxBatch(ctx, now, limit)
	if err != nil {
		return 0, err
	}
	processed := 0
	for _, entry := range batch {
		var syncErr error
		if p.cfg.SyncHandler != nil {
			syncErr = p.cfg.SyncHandler(ctx, entry)
		}
		if cErr := p.store.CompleteSyncOutbox(ctx, entry.ID, syncErr); cErr != nil {
			return processed, cErr
		}
		if syncErr == nil {
			processed++
		}
	}
	return processed, nil
}

func (p *Plugin) startBackgroundWorkers(ctx context.Context) {
	remInterval := p.cfg.ReminderInterval
	if remInterval <= 0 {
		remInterval = 30 * time.Second
	}
	outboxInterval := p.cfg.OutboxInterval
	if outboxInterval <= 0 {
		outboxInterval = 15 * time.Second
	}

	go func() {
		remTicker := time.NewTicker(remInterval)
		outboxTicker := time.NewTicker(outboxInterval)
		defer remTicker.Stop()
		defer outboxTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case t := <-remTicker.C:
				if _, err := p.DispatchUpcomingReminders(ctx, t.UTC(), 50); err != nil {
					slog.Warn("workspace-calendar reminder dispatch failed", "error", err)
				}
			case t := <-outboxTicker.C:
				if _, err := p.ProcessSyncOutbox(ctx, t.UTC(), 20); err != nil {
					slog.Warn("workspace-calendar sync outbox processing failed", "error", err)
				}
			}
		}
	}()
}
