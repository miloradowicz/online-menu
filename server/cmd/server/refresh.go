package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/miloradowicz/online-tv-menu/server/internal/auth"
	"github.com/miloradowicz/online-tv-menu/server/internal/db/queries"
)

// refreshEvery is how often the refresh job looks for due sessions (SPEC §4.3).
const refreshEvery = time.Minute

// refresher is the background job that re-checks each session's role with Microsoft about hourly
// (SPEC §4.3, agreed 2026-12-11): no request waits on Microsoft, idle sessions are checked too, and
// one goroutine refreshing the sessions one after another never redeems a token twice at once.
type refresher struct {
	log      *slog.Logger
	pool     *pgxpool.Pool
	provider *auth.Provider
	sealer   *auth.Sealer
	now      func() time.Time
}

// every calls f at once, then every interval, until ctx is cancelled. A call that runs late delays
// the next; calls never overlap.
func every(ctx context.Context, interval time.Duration, f func(context.Context)) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		f(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// run runs the job until ctx is cancelled.
func (r *refresher) run(ctx context.Context) { every(ctx, refreshEvery, r.round) }

// round deletes expired sessions and attempts, then refreshes every session that is due. The
// database not answering ends the round; the next one tries again.
func (r *refresher) round(ctx context.Context) {
	now := r.now()
	q := queries.New(r.pool)
	err := errors.Join(q.DeleteExpiredSessions(ctx, now), q.DeleteExpiredSignInAttempts(ctx, now))
	var due []queries.DueSessionsRow
	if err == nil {
		due, err = q.DueSessions(ctx, now)
	}
	if err != nil {
		if ctx.Err() == nil {
			r.log.Warn("session refresh: the database doesn't answer", "err", err)
		}
		return
	}
	for _, s := range due {
		if ctx.Err() != nil {
			return
		}
		if err := r.refresh(ctx, q, s); err != nil {
			if ctx.Err() == nil {
				r.log.Warn("session refresh: the database doesn't answer", "session", s.ID, "err", err)
			}
			return
		}
	}
}

// refresh refreshes one session (SPEC §4.3): the role and name updated; no role, a refusal or a token
// that doesn't decrypt ends it; Microsoft not reached keeps it and tries again in 5 minutes. The
// error is the database's.
func (r *refresher) refresh(ctx context.Context, q *queries.Queries, s queries.DueSessionsRow) error {
	end := func(why string, args ...any) error {
		r.log.Info("session ended: "+why, append([]any{"session", s.ID, "user", s.UserID}, args...)...)
		return q.EndSession(ctx, s.ID)
	}
	token, err := r.sealer.Open(s.RefreshToken, s.ID)
	if err != nil {
		return end("its refresh token doesn't decrypt")
	}
	id, err := r.provider.Refresh(ctx, token, s.UserID)
	now := r.now()
	switch {
	case errors.Is(err, auth.ErrUnavailable):
		r.log.Warn("session refresh: Microsoft can't be reached; trying again later", "session", s.ID, "err", err)
		return q.PostponeRefresh(ctx, queries.PostponeRefreshParams{ID: s.ID, RefreshDueAt: now.Add(auth.RefreshRetry)})
	case err != nil:
		return end("Microsoft refused the refresh", "err", err)
	}
	role := auth.RoleFromClaim(id.Roles)
	if role == nil {
		return end("the user has no role any more")
	}
	// The name, as Microsoft now gives it, and the session's new role and token, together.
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		q := queries.New(tx)
		if err := q.SaveUser(ctx, queries.SaveUserParams{ID: s.UserID, Name: id.Name, SeenAt: now}); err != nil {
			return err
		}
		return q.SetRefreshed(ctx, queries.SetRefreshedParams{
			ID: s.ID, Role: role, RefreshToken: r.sealer.Seal(id.RefreshToken, s.ID),
			RoleCheckedAt: now, RefreshDueAt: now.Add(auth.RefreshInterval),
		})
	})
}
