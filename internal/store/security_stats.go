package store

import (
	"context"
	"time"
)

// SecurityStats counts security scans and their findings. Scans are those
// queued in the period, whatever their state; Complete, Partial and Failed
// are the ended ones of them. New are the findings a scan first found in the
// period, and Fixed those a scan fixed in it that are still fixed. Open,
// OpenCritical and OpenHigh are the findings open now: no period applies.
type SecurityStats struct {
	Scans, Complete, Partial, Failed int
	Open, OpenCritical, OpenHigh     int
	New, Fixed                       int
}

// SecurityStats counts the scans, and the findings, of the projects v lets
// be read, over the period from since to now. A finding has no project ID of
// its own, so the scan that found it last decides who sees it, by
// SecurityScanList's rule.
func (s *Store) SecurityStats(ctx context.Context, v Visibility, since time.Time) (SecurityStats, error) {
	var c SecurityStats
	if v.none() {
		return c, nil
	}
	cond, args := visibleCondOn(v, 2, "l.instance", "l.project", "l.project_id")
	args = append([]any{since}, args...)
	if err := s.pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE l.state = 'complete'),
			count(*) FILTER (WHERE l.state = 'partial'), count(*) FILTER (WHERE l.state = 'failed')
		FROM security_scans l WHERE l.queued_at >= $1::timestamptz`+cond, args...).
		Scan(&c.Scans, &c.Complete, &c.Partial, &c.Failed); err != nil {
		return SecurityStats{}, err
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE f.state = 'open'),
			count(*) FILTER (WHERE f.state = 'open' AND f.severity = 'critical'),
			count(*) FILTER (WHERE f.state = 'open' AND f.severity = 'high'),
			count(*) FILTER (WHERE a.finished_at >= $1::timestamptz),
			count(*) FILTER (WHERE f.state = 'fixed' AND x.finished_at >= $1::timestamptz)
		FROM security_findings f
		JOIN security_scans l ON l.id = f.last_scan_id
		JOIN security_scans a ON a.id = f.first_scan_id
		LEFT JOIN security_scans x ON x.id = f.fixed_scan_id
		WHERE true`+cond, args...).
		Scan(&c.Open, &c.OpenCritical, &c.OpenHigh, &c.New, &c.Fixed); err != nil {
		return SecurityStats{}, err
	}
	return c, nil
}
