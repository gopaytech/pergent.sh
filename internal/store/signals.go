package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// signalChannel is the Postgres channel of every signal. Channels are per
// database.
const signalChannel = "pergent_sh"

// The kinds of a Signal.
const (
	SignalWake          = "wake"
	SignalCI            = "ci"
	SignalReconcileSoon = "reconcile_soon"
	SignalRecheck       = "recheck_readiness"
	SignalWantGraph     = "want_graph"
	SignalConfig        = "config"
)

// The loops a signal can name in Loop. Graphs need no wake: want_graph wakes
// that loop, and it looks every 10 s.
const (
	LoopEngine   = "engine"
	LoopScans    = "scans"
	LoopSecurity = "security"
)

// Signal is a short message from one pod to every pod, itself included.
// Postgres does not keep it: a pod that does not listen never gets it.
type Signal struct {
	Kind     string `json:"kind"`
	Loop     string `json:"loop,omitempty"`
	Instance string `json:"instance,omitempty"`
	Project  string `json:"project,omitempty"`
	All      bool   `json:"all,omitempty"`
	From     string `json:"from,omitempty"`
}

// The limits of the connection of Listen. listenIdle is the longest quiet time
// before a ping checks that the connection still works, and listenPingTimeout is
// for each statement: LISTEN and that ping. The connect and the ping of a
// GraphLock have the same limits. They are variables only so that a test can
// shorten them.
var (
	listenIdle           = 30 * time.Second
	listenConnectTimeout = 5 * time.Second
	listenPingTimeout    = 5 * time.Second
)

const listenCloseTimeout = 5 * time.Second

// Notify sends sigs to every listener, in their order and in one statement, so
// either all of them are sent or none. Without any it does nothing. Under a term
// it is fenced like any write, so a pod that lost the lease sends nothing.
func (s *Store) Notify(ctx context.Context, sigs ...Signal) error {
	if len(sigs) == 0 {
		return nil
	}
	payloads := make([]string, len(sigs))
	for i, sig := range sigs {
		payload, err := json.Marshal(sig)
		if err != nil {
			return fmt.Errorf("store: notify: %w", err)
		}
		payloads[i] = string(payload)
	}
	// Each signal is a message of its own: Postgres takes less than 8000 bytes
	// in one.
	if _, err := s.pool.Exec(ctx, `SELECT pg_notify('`+signalChannel+`', p) FROM unnest($1::text[]) AS p`, payloads); err != nil {
		return fmt.Errorf("store: notify: %w", err)
	}
	return nil
}

// Listen calls hear for each signal until ctx ends or the connection fails, so
// it always returns an error. It calls ready once, when no later signal can be
// missed. Signals sent before that, or between two calls, are lost.
//
// It has a connection of its own, so it takes no place in the pool.
func (s *Store) Listen(ctx context.Context, ready func(), hear func(Signal)) error {
	conn, err := s.connectAlone(ctx)
	if err != nil {
		return fmt.Errorf("store: listen: connect: %w", err)
	}
	defer closeAlone(conn)
	// A server or a pooler can take the connection and then hang.
	startCtx, cancel := context.WithTimeout(ctx, listenPingTimeout)
	_, err = conn.Exec(startCtx, "LISTEN "+signalChannel)
	cancel()
	if err != nil {
		return fmt.Errorf("store: listen: %w", err)
	}
	ready()
	for {
		waitCtx, cancel := context.WithTimeout(ctx, listenIdle)
		n, err := conn.WaitForNotification(waitCtx)
		cancel()
		if ctx.Err() != nil {
			return fmt.Errorf("store: listen: %w", ctx.Err())
		}
		switch {
		case err == nil:
			var sig Signal
			if json.Unmarshal([]byte(n.Payload), &sig) == nil {
				hear(sig)
			}
		case pgconn.Timeout(err):
			// A quiet time. A dead network gives no error to a connection
			// that only reads, so ask the server.
			if err := ping(ctx, conn); err != nil {
				return fmt.Errorf("store: listen: ping: %w", err)
			}
		default:
			return fmt.Errorf("store: listen: %w", err)
		}
	}
}

// connectAlone opens a connection that is not one of the pool. The caller closes
// it with closeAlone.
func (s *Store) connectAlone(ctx context.Context) (*pgx.Conn, error) {
	cfg := s.pool.Config().ConnConfig // a copy, with the search path
	if t := cfg.ConnectTimeout; t <= 0 || t > listenConnectTimeout {
		cfg.ConnectTimeout = listenConnectTimeout
	}
	return pgx.ConnectConfig(ctx, cfg)
}

// closeAlone closes a connection of connectAlone. It takes no context: the one
// of the caller is often cancelled by then, and the server should still be told.
func closeAlone(conn *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), listenCloseTimeout)
	defer cancel()
	_ = conn.Close(ctx)
}

func ping(ctx context.Context, conn *pgx.Conn) error {
	ctx, cancel := context.WithTimeout(ctx, listenPingTimeout)
	defer cancel()
	return conn.Ping(ctx)
}
