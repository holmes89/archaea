package testutil

import (
	"database/sql"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestDatabaseNameIsUniqueLowerAndShort(t *testing.T) {
	a, err := databaseName("MyDB")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := databaseName("MyDB")
	if a == b {
		t.Fatalf("two calls gave the same name %q", a)
	}
	if !regexp.MustCompile(`^mydb_[0-9a-f]{8}$`).MatchString(a) {
		t.Fatalf("name %q", a)
	}
	long, _ := databaseName(strings.Repeat("x", 80))
	if len(long) > 63 {
		t.Fatalf("name is %d bytes, Postgres allows 63", len(long))
	}
}

// Runs only where a server is given, as in CI with a Postgres service:
// TEST_POSTGRES_URL=postgres://user:pass@host:5432/postgres?sslmode=disable
func TestSetupPostgresUsesTheServerInTestPostgresURL(t *testing.T) {
	if os.Getenv(PostgresURLEnv) == "" {
		t.Skip(PostgresURLEnv + " not set")
	}
	open := func(dsn string) (*sql.DB, error) { return sql.Open("postgres", "postgres://"+dsn) }
	ping := func(dsn string) error {
		db, err := open(dsn)
		if err != nil {
			return err
		}
		defer db.Close() //nolint:errcheck
		return db.Ping()
	}

	dsn1, cleanup1 := SetupPostgres("ignored", "ignored", "testutil", ping)
	dsn2, cleanup2 := SetupPostgres("ignored", "ignored", "testutil", ping)
	defer cleanup2()
	if dsn1 == dsn2 {
		t.Fatalf("both calls got %q; each must get its own database", dsn1)
	}

	db, err := open(dsn1)
	if err != nil {
		t.Fatal(err)
	}
	var name string
	if err := db.QueryRow("SELECT current_database()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(name, "testutil_") || !strings.Contains(dsn1, "/"+name) {
		t.Fatalf("connected to %q with dsn %q", name, dsn1)
	}
	if _, err := db.Exec("CREATE TABLE t (id int)"); err != nil {
		t.Fatal(err)
	}
	db.Close() //nolint:errcheck

	cleanup1()
	if err := ping(dsn1); err == nil {
		t.Fatalf("database %s still exists after cleanup", name)
	}
}
