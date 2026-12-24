package storetest

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/gopaytech/pergent.sh/internal/store"
)

var ctx = context.Background()

// open returns a copy and a connection to it, closed before the copy goes
// back to the pool.
func open(t *testing.T) (string, *pgx.Conn) {
	t.Helper()
	dbURL := URL(t, store.OpenInSchema)
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(u.Path, "/"), conn
}

func exec(t *testing.T, conn *pgx.Conn, q string) {
	t.Helper()
	if _, err := conn.Exec(ctx, q); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func count(t *testing.T, conn *pgx.Conn, q string) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(ctx, q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// A copy holds every migration and no other rows.
func TestCopyIsMigrated(t *testing.T) {
	_, conn := open(t)
	files, err := filepath.Glob("../migrations/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("migrations = %v, %v", files, err)
	}
	if n := count(t, conn, `SELECT count(*) FROM `+Schema+`.schema_migrations`); n != len(files) {
		t.Errorf("schema_migrations rows = %d, want %d", n, len(files))
	}
	if n := count(t, conn, `SELECT count(*) FROM `+Schema+`.accounts`); n != 0 {
		t.Errorf("accounts rows = %d, want 0", n)
	}
}

// Two copies share nothing: a row in one is not in the other.
func TestCopiesAreIsolated(t *testing.T) {
	a, connA := open(t)
	b, connB := open(t)
	if a == b {
		t.Fatalf("both copies are %s", a)
	}
	exec(t, connA, `INSERT INTO `+Schema+`.teams (name, role, created_at) VALUES ('devs', 'maintainer', now())`)
	if n := count(t, connB, `SELECT count(*) FROM `+Schema+`.teams`); n != 0 {
		t.Errorf("teams rows in b = %d, want 0", n)
	}
}

// After rows and sequences are used, a reset gives a fresh copy back.
func TestResetCleansData(t *testing.T) {
	name, conn := open(t)
	exec(t, conn, `INSERT INTO `+Schema+`.teams (name, role, created_at) VALUES ('devs', 'maintainer', now())`)
	exec(t, conn, `SELECT nextval('`+Schema+`.audit_log_id_seq')`)
	if err := shared.reset(ctx, name); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if n := count(t, conn, `SELECT count(*) FROM `+Schema+`.teams`); n != 0 {
		t.Errorf("teams rows after reset = %d, want 0", n)
	}
	if n := count(t, conn, `SELECT count(*) FROM pg_sequences WHERE last_value IS NOT NULL`); n != 0 {
		t.Errorf("used sequences after reset = %d, want 0", n)
	}
	// The identity starts again, as in a fresh copy.
	var id int64
	if err := conn.QueryRow(ctx, `INSERT INTO `+Schema+`.teams (name, role, created_at)
		VALUES ('ops', 'maintainer', now()) RETURNING id`).Scan(&id); err != nil || id != 1 {
		t.Errorf("first team id after reset = %d, %v; want 1", id, err)
	}
}

// A copy a test changed in a way a reset cannot undo is never reused.
func TestResetRefusesChangedCopy(t *testing.T) {
	for _, change := range []string{
		`ALTER TABLE ` + Schema + `.teams ADD COLUMN x int`,
		`ALTER TABLE ` + Schema + `.teams DROP COLUMN role`,
		`CREATE INDEX teams_x ON ` + Schema + `.teams (created_at)`,
		`CREATE TABLE public.extra (id int)`,
		`CREATE FUNCTION ` + Schema + `.f() RETURNS int LANGUAGE sql AS 'SELECT 1'`,
		`DELETE FROM ` + Schema + `.schema_migrations WHERE version = 1`,
		`INSERT INTO ` + Schema + `.teams (name, role, created_at) SELECT 't' || g, 'maintainer', now()
			FROM generate_series(1, 200) g; ANALYZE ` + Schema + `.teams`,
	} {
		t.Run(change, func(t *testing.T) {
			name, conn := open(t)
			exec(t, conn, change)
			if err := shared.reset(ctx, name); err == nil {
				t.Errorf("reset after %q = nil, want an error", change)
			}
		})
	}
}

func TestWithDatabase(t *testing.T) {
	for _, c := range []struct{ base, want string }{
		{"postgres://u:p@h:5432/db?sslmode=disable", "postgres://u:p@h:5432/x?sslmode=disable"},
		{"postgresql://h/db", "postgresql://h/x"},
		{"host=h dbname=db", "host=h dbname=db dbname=x"},
	} {
		got, err := withDatabase(c.base, "x")
		if err != nil || got != c.want {
			t.Errorf("withDatabase(%q) = %q, %v; want %q", c.base, got, err, c.want)
		}
	}
}

// A test's store pool is capped, in both URL forms, so parallel tests stay
// under the server's max_connections.
func TestPoolURL(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"postgres://h/db", "postgres://h/db?pool_max_conns=4"},
		{"postgres://h/db?sslmode=disable", "postgres://h/db?sslmode=disable&pool_max_conns=4"},
		{"host=h dbname=db", "host=h dbname=db pool_max_conns=4"},
	} {
		if got := PoolURL(c.in); got != c.want {
			t.Errorf("PoolURL(%q) = %q; want %q", c.in, got, c.want)
		}
	}
}

// A new template retires what an older migration hash left: its template,
// build and free copies, and the copies of binaries that stopped. A copy
// whose owner still runs stays.
func TestTemplateRetiresOldHash(t *testing.T) {
	open(t) // sets shared up
	st := shared
	old := "0123456789abcdef"
	if old == st.tmpl.hash() {
		t.Fatal("the old hash is the current hash")
	}
	live, dead := int32(0x7ffffff0), int32(0x7ffffff1)
	lock, err := pgx.Connect(ctx, st.base)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close(ctx)
	if _, err := lock.Exec(ctx, `SELECT pg_advisory_lock($1, $2)`, lockClass, live); err != nil {
		t.Fatal(err)
	}
	liveCopy := fmt.Sprintf("%s%08x_live", prefixUsed, live)
	oldTemplate := "pergent_tmpl_" + old
	gone := []string{
		oldTemplate,
		"pergent_build_" + old,
		prefixFree + old + "_a",
		prefixFree + old + "_b",
		fmt.Sprintf("%s%08x_dead", prefixUsed, dead),
	}
	oids := map[string]uint32{} // a database keeps its oid when it is renamed
	var retired []string
	var dirtyTemplate string
	func() {
		conn, err := st.admin.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		// Another test binary that starts now would retire these databases
		// too, before the test is done with them. It needs the build lock for
		// that.
		if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1, 0)`, lockClass); err != nil {
			t.Fatal(err)
		}
		defer conn.Exec(ctx, `SELECT pg_advisory_unlock($1, 0)`, lockClass) //nolint:errcheck // the session ends at exit
		for _, name := range append([]string{liveCopy}, gone...) {
			st.drop(ctx, name)
			if _, err := conn.Exec(ctx, "CREATE DATABASE "+ident(name)); err != nil {
				t.Fatal(err)
			}
			var oid uint32
			if err := conn.QueryRow(ctx, `SELECT oid FROM pg_database WHERE datname = $1`, name).Scan(&oid); err != nil {
				t.Fatal(err)
			}
			oids[name] = oid
		}
		if _, err := conn.Exec(ctx, "ALTER DATABASE "+ident(oldTemplate)+" WITH IS_TEMPLATE true ALLOW_CONNECTIONS false"); err != nil {
			t.Fatal(err)
		}
		if retired, err = st.retire(ctx, conn, st.tmpl.hash()); err != nil {
			t.Fatalf("retire: %v", err)
		}
		for _, name := range gone {
			var now string
			if err := conn.QueryRow(ctx, `SELECT datname FROM pg_database WHERE oid = $1`, oids[name]).Scan(&now); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if !strings.HasPrefix(now, prefixDirty) || !slices.Contains(retired, now) {
				t.Errorf("%s is now %s, want one of the retired %v", name, now, retired)
			}
			if name == oldTemplate {
				dirtyTemplate = now
			}
		}
		if !slices.Contains(databases(t, prefixUsed), liveCopy) {
			t.Errorf("%s of a running owner was retired", liveCopy)
		}
	}()

	// A template needs one more step before it can be dropped. Only this one
	// is waited for: each drop forces a checkpoint, which can take 20 seconds
	// on a busy server. The worker, or a later binary, drops the others.
	// Another binary can drop it at the same moment, and then one of the two
	// may fail: so try again.
	for range 5 {
		if st.drop(ctx, dirtyTemplate); !slices.Contains(databases(t, prefixDirty), dirtyTemplate) {
			break
		}
	}
	if slices.Contains(databases(t, prefixDirty), dirtyTemplate) {
		t.Errorf("the old template %s was not dropped", dirtyTemplate)
	}
	liveDirty := prefixDirty + hex.EncodeToString(randomBytes(8))
	if err := st.rename(ctx, liveCopy, liveDirty); err != nil {
		t.Errorf("rename %s: %v", liveCopy, err)
	}
	for _, name := range append(retired, liveDirty) {
		if name != dirtyTemplate {
			st.dropLater(name)
		}
	}
}

// A template, build or free copy of another migration hash stays while a
// running binary uses that hash: another worktree with other migrations can
// run its tests on the same server. It goes once no binary uses the hash.
func TestTemplateKeepsLiveHash(t *testing.T) {
	open(t) // sets shared up
	st := shared
	other := "fedcba9876543210"
	if other == st.tmpl.hash() {
		t.Fatal("the other hash is the current hash")
	}
	lock, err := pgx.Connect(ctx, st.base)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close(ctx)
	if _, err := lock.Exec(ctx, `SELECT pg_advisory_lock_shared($1, $2)`, hashLockClass, hashKey(other)); err != nil {
		t.Fatal(err)
	}
	kept := []string{
		"pergent_tmpl_" + other,
		"pergent_build_" + other,
		prefixFree + other + "_a",
	}
	for _, name := range kept {
		st.drop(ctx, name)
		if _, err := st.admin.Exec(ctx, "CREATE DATABASE "+ident(name)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.drop(context.Background(), name) })
	}
	if _, err := st.admin.Exec(ctx, "ALTER DATABASE "+ident(kept[0])+" WITH IS_TEMPLATE true"); err != nil {
		t.Fatal(err)
	}

	if _, err := loadTemplate(ctx, st, st.tmpl.name, store.OpenInSchema); err != nil {
		t.Fatalf("loadTemplate: %v", err)
	}
	all := databases(t, "pergent_")
	for _, name := range kept {
		if !slices.Contains(all, name) {
			t.Errorf("%s was retired while a binary uses its hash", name)
		}
	}
	if !slices.Contains(all, st.tmpl.name) {
		t.Errorf("the current template %s is gone", st.tmpl.name)
	}

	if _, err := lock.Exec(ctx, `SELECT pg_advisory_unlock_shared($1, $2)`, hashLockClass, hashKey(other)); err != nil {
		t.Fatal(err)
	}
	if _, err := loadTemplate(ctx, st, st.tmpl.name, store.OpenInSchema); err != nil {
		t.Fatalf("loadTemplate: %v", err)
	}
	all = databases(t, "pergent_")
	for _, name := range kept {
		if slices.Contains(all, name) {
			t.Errorf("%s is still there after no binary uses its hash", name)
		}
	}
}

func databases(t *testing.T, prefix string) []string {
	t.Helper()
	rows, err := shared.admin.Query(ctx, `SELECT datname FROM pg_database WHERE starts_with(datname, $1)`, prefix)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return names
}
