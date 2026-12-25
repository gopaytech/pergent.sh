// Package store is the PostgreSQL store for runs, merge-request state and
// projects. It imports no other internal package.
package store

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"embed"
	"errors"
	"fmt"
	"net"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// migrationLockKey is the pg_advisory_xact_lock key that serialises Migrate
// across replicas.
const migrationLockKey = 0x70657267 // "perg"

// Store is the handle on the database. It is safe for concurrent use.
type Store struct {
	pool   *fencedPool
	schema string // set only by OpenInSchema
}

// Open connects to the database at url and checks the connection.
func Open(ctx context.Context, url string) (*Store, error) {
	return open(ctx, url, "")
}

// OpenForLease is Open with a small pool for the lease statements only,
// whatever the pool sizes in url say (leaseConfig). The engine and the HTTP
// server can use every connection of the normal pool, and a renew that waits for
// one could lose the lease. It runs no migrations.
func OpenForLease(ctx context.Context, url string) (*Store, error) {
	cfg, err := leaseConfig(url)
	if err != nil {
		return nil, err
	}
	return connect(ctx, cfg, "")
}

var schemaName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// OpenInSchema is like Open but binds every connection to the given schema,
// creating it if needed. It exists so tests can isolate themselves; DropSchema
// removes the schema again.
func OpenInSchema(ctx context.Context, url, schema string) (*Store, error) {
	if !schemaName.MatchString(schema) {
		return nil, fmt.Errorf("store: invalid schema name %q", schema)
	}
	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("store: connect: %w", err)
	}
	_, err = admin.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+pgx.Identifier{schema}.Sanitize())
	admin.Close()
	if err != nil {
		return nil, fmt.Errorf("store: create schema: %w", err)
	}
	return open(ctx, url, schema)
}

func open(ctx context.Context, url, schema string) (*Store, error) {
	cfg, err := poolConfig(url, schema)
	if err != nil {
		return nil, err
	}
	return connect(ctx, cfg, schema)
}

// poolConfig reads url, a connection string with any pool_* setting in it.
func poolConfig(url, schema string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("store: parse database url: %w", err)
	}
	if schema != "" {
		cfg.ConnConfig.RuntimeParams["search_path"] = schema
	}
	return cfg, nil
}

// leaseConnectTimeout is the longest one try to connect for the lease may take.
// Each address of the database has a try of its own. When a host name has several
// addresses and sslmode is prefer, each has two: with TLS and without. The 3 s
// limit of a lease statement ends only the wait of the elector: pgx goes on with a
// connect that hangs, for 2 minutes when nothing else is set. Two such connects
// would fill the pool, and this pod could not lead until one of them ends.
const leaseConnectTimeout = 5 * time.Second

// leaseConfig is poolConfig for OpenForLease. The elector runs one statement at
// a time, so one connection is open in the normal case, also when url asks for
// a minimum. There is room for a second one because pgx holds the place of a
// connection that stopped answering for up to 15 s, while it tries to cancel
// the statement. The next renew must not wait for that: the term would end with
// a healthy database. A shorter connect_timeout in url is kept.
func leaseConfig(url string) (*pgxpool.Config, error) {
	cfg, err := poolConfig(url, "")
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = 2
	cfg.MinConns, cfg.MinIdleConns = 0, 0
	if t := cfg.ConnConfig.ConnectTimeout; t <= 0 || t > leaseConnectTimeout {
		cfg.ConnConfig.ConnectTimeout = leaseConnectTimeout
	}
	return cfg, nil
}

func connect(ctx context.Context, cfg *pgxpool.Config, schema string) (*Store, error) {
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: ping: %w", err)
	}
	return &Store{pool: &fencedPool{pool}, schema: schema}, nil
}

// Close releases the connection pool.
func (s *Store) Close() { s.pool.Close() }

// Ping checks that the pool has a connection and that the database answers on
// it. Its error does not name the user, the host or the database, so it can go
// to a log.
func (s *Store) Ping(ctx context.Context) error { return pingError(s.pool.Ping(ctx)) }

// pingError is the cause of a failed ping, without the names and addresses that
// pgx, net and x509 add to it.
func pingError(err error) error {
	var (
		pg      *pgconn.PgError
		dns     *net.DNSError
		op      *net.OpError
		connect *pgconn.ConnectError
	)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("store: ping: %w", context.DeadlineExceeded)
	case errors.As(err, &pg):
		// The message can name the user.
		return fmt.Errorf("store: ping: the database refused it: SQLSTATE %s", pg.Code)
	case errors.As(err, &dns): // before OpError, which can hold one
		return errors.New("store: ping: " + lookupProblem(dns))
	case certificateExpired(err):
		return errors.New("store: ping: the certificate of the database has expired or is not valid yet")
	case certificateRefused(err):
		return errors.New("store: ping: the certificate of the database is not trusted")
	case strings.Contains(err.Error(), "server refused TLS connection"): // pgx has no type for it
		return errors.New("store: ping: the database refused TLS")
	case errors.As(err, &op):
		return fmt.Errorf("store: ping: %s: %w", op.Op, op.Err)
	case errors.As(err, &connect):
		return errors.New("store: ping: couldn't connect")
	}
	return fmt.Errorf("store: ping: %w", err)
}

// lookupProblem says why a host name was not found. The text of the error can
// hold the addresses of the pod and of the DNS server.
func lookupProblem(err *net.DNSError) string {
	switch {
	case err.IsNotFound:
		return "the host name is not known"
	case err.IsTimeout:
		return "the lookup of the host name timed out"
	}
	return "the lookup of the host name failed"
}

func certificateExpired(err error) bool {
	var invalid x509.CertificateInvalidError
	return errors.As(err, &invalid) && invalid.Reason == x509.Expired
}

// certificateRefused says whether the check of the server's certificate failed.
// With sslmode=verify-ca pgx checks it itself, and gives the x509 error alone.
func certificateRefused(err error) bool {
	var (
		verify  *tls.CertificateVerificationError
		invalid x509.CertificateInvalidError
		host    x509.HostnameError
		unknown x509.UnknownAuthorityError
	)
	return errors.As(err, &verify) || errors.As(err, &invalid) || errors.As(err, &host) || errors.As(err, &unknown)
}

// Now returns the database's clock at the call (clock_timestamp, not the start
// of a transaction). The runs' created_at comes from this clock, so a time that
// is compared with it must come from here too, not from the pod's clock.
func (s *Store) Now(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now)
	return now, err
}

// DropSchema drops the schema a store was opened with by OpenInSchema, and
// everything in it. It refuses on a store opened with Open.
func (s *Store) DropSchema(ctx context.Context) error {
	if s.schema == "" {
		return errors.New("store: not opened with OpenInSchema")
	}
	_, err := s.pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+pgx.Identifier{s.schema}.Sanitize()+" CASCADE")
	return err
}

// Migrate applies the embedded migrations that have not run yet, in name
// order, each in its own transaction under an advisory lock, so concurrent
// callers (several replicas, a rollout) apply each one once.
func (s *Store) Migrate(ctx context.Context) error {
	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		version, err := migrationVersion(name)
		if err != nil {
			return err
		}
		sql, err := migrationFS.ReadFile(path.Join("migrations", name))
		if err != nil {
			return err
		}
		if err := s.applyMigration(ctx, version, name, string(sql)); err != nil {
			return fmt.Errorf("store: migration %s: %w", name, err)
		}
	}
	return nil
}

func migrationVersion(name string) (int, error) {
	prefix, _, _ := strings.Cut(name, "_")
	v, err := strconv.Atoi(prefix)
	if err != nil {
		return 0, fmt.Errorf("store: migration %q has no numeric prefix", name)
	}
	return v, nil
}

func (s *Store) applyMigration(ctx context.Context, version int, name, sql string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, migrationLockKey); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version integer PRIMARY KEY)`); err != nil {
		return err
	}
	var applied bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`, version).Scan(&applied); err != nil {
		return err
	}
	if applied {
		return nil
	}
	if _, err := tx.Exec(ctx, sql); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, version); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
