// Package testutil provides helpers for integration tests.
package testutil

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/lib/pq"
	docker "github.com/ory/dockertest/v3/docker"

	dockertest "github.com/ory/dockertest/v3"
)

// PostgresURLEnv names the environment variable that points SetupPostgres at
// an existing Postgres server instead of a new container, for CI that runs
// Postgres as a service and gives tests no Docker socket (Woodpecker). The
// value is a URL whose user may create databases, for example
// postgres://ci:ci@postgres:5432/postgres?sslmode=disable.
const PostgresURLEnv = "TEST_POSTGRES_URL"

// SetupPostgres starts a postgres:16-alpine container and waits until the
// provided connect function returns nil. Returns the DSN (without the
// "postgres://" prefix) and a cleanup function that purges the container.
//
// Typical usage in TestMain:
//
//	func TestMain(m *testing.M) {
//	    dsn, cleanup := testutil.SetupPostgres("myuser", "mypass", "mydb",
//	        func(dsn string) error {
//	            db, err := repo.NewDatabase(dsn, false)
//	            if err != nil { return err }
//	            return db.Close()
//	        },
//	    )
//	    defer cleanup()
//	    // run migrations, then m.Run()
//	}
//
// When TEST_POSTGRES_URL is set (see PostgresURLEnv), no container is
// started: SetupPostgres creates a new, empty database on that server, named
// dbName plus a random suffix, and cleanup drops it. user and password are
// then ignored; the DSN carries the server's credentials. Each call still
// gets a database of its own, as it would get a container of its own.
//
// Calls log.Fatalf on unrecoverable errors (container start failure, timeout).
func SetupPostgres(user, password, dbName string, connect func(dsn string) error) (dsn string, cleanup func()) {
	if server := os.Getenv(PostgresURLEnv); server != "" {
		return setupOnServer(server, dbName, connect)
	}

	pool, err := dockertest.NewPool("")
	if err != nil {
		log.Fatalf("testutil: could not connect to Docker: %v", err)
	}

	resource, err := pool.RunWithOptions(&dockertest.RunOptions{
		Repository: "postgres",
		Tag:        "16-alpine",
		Env: []string{
			"POSTGRES_USER=" + user,
			"POSTGRES_PASSWORD=" + password,
			"POSTGRES_DB=" + dbName,
		},
	}, func(config *docker.HostConfig) {
		config.AutoRemove = true
		config.RestartPolicy = docker.RestartPolicy{Name: "no"}
	})
	if err != nil {
		log.Fatalf("testutil: could not start postgres container: %v", err)
	}

	// Use 127.0.0.1 rather than localhost: localhost can resolve to ::1, but
	// Docker publishes the container port on IPv4 only, so dials get refused.
	dsn = fmt.Sprintf("%s:%s@127.0.0.1:%s/%s?sslmode=disable",
		user, password, resource.GetPort("5432/tcp"), dbName)

	// Allow extra time on loaded machines (default is 60s).
	pool.MaxWait = 120 * time.Second
	if err := pool.Retry(func() error { return connect(dsn) }); err != nil {
		pool.Purge(resource) //nolint:errcheck
		log.Fatalf("testutil: postgres never became ready: %v", err)
	}

	cleanup = func() {
		if err := pool.Purge(resource); err != nil {
			fmt.Fprintf(os.Stderr, "testutil: could not purge postgres container: %v\n", err)
		}
	}

	return dsn, cleanup
}

// setupOnServer creates a fresh database on an existing server for
// SetupPostgres.
func setupOnServer(server, dbName string, connect func(dsn string) error) (string, func()) {
	u, err := url.Parse(server)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" {
		log.Fatalf("testutil: %s must be a postgres:// URL", PostgresURLEnv)
	}

	admin, err := sql.Open("postgres", server)
	if err != nil {
		log.Fatalf("testutil: open %s: %v", PostgresURLEnv, err)
	}
	defer admin.Close() //nolint:errcheck
	// A CI service may still be starting when the tests begin.
	if err := retry(120*time.Second, admin.Ping); err != nil {
		log.Fatalf("testutil: postgres at %s never became ready: %v", u.Redacted(), err)
	}

	name, err := databaseName(dbName)
	if err != nil {
		log.Fatalf("testutil: %v", err)
	}
	if _, err := admin.Exec("CREATE DATABASE " + pq.QuoteIdentifier(name)); err != nil {
		log.Fatalf("testutil: create database %s: %v", name, err)
	}

	u.Path = "/" + name
	dsn := strings.TrimPrefix(u.String(), u.Scheme+"://")

	drop := func() error {
		db, err := sql.Open("postgres", server)
		if err != nil {
			return err
		}
		defer db.Close() //nolint:errcheck
		_, err = db.Exec("DROP DATABASE IF EXISTS " + pq.QuoteIdentifier(name) + " WITH (FORCE)")
		return err
	}
	if err := retry(120*time.Second, func() error { return connect(dsn) }); err != nil {
		_ = drop()
		log.Fatalf("testutil: database %s never became ready: %v", name, err)
	}

	return dsn, func() {
		if err := drop(); err != nil {
			fmt.Fprintf(os.Stderr, "testutil: could not drop database %s: %v\n", name, err)
		}
	}
}

// databaseName is dbName with a random suffix, so concurrent test packages on
// one server never share a database. Postgres folds unquoted names to lower
// case and limits them to 63 bytes; the name is quoted, but kept lower case
// and short so it reads the same in psql.
func databaseName(dbName string) (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	base := strings.ToLower(dbName)
	if len(base) > 50 {
		base = base[:50]
	}
	return base + "_" + hex.EncodeToString(b), nil
}

func retry(max time.Duration, f func() error) error {
	deadline := time.Now().Add(max)
	for {
		err := f()
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(time.Second)
	}
}
