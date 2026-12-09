// Package dbtest gives tests a real PostgreSQL (SPEC §14.7: the database is never mocked). One
// container, of the version production runs, is started per test binary through testcontainers;
// every test gets a new, empty database of its own in it, dropped when the test ends. Docker must be
// running.
package dbtest

import (
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// Image is PostgreSQL's image, the same major version as in production (SPEC §14.3).
const Image = "postgres:19"

const (
	user     = "otm"
	password = "test-only"
)

var (
	once     sync.Once
	hostPort string // the container's address on this machine
	startErr error
)

// start starts the container once per test binary. testcontainers removes it when the binary ends.
func start() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute) // the first run pulls the image
	defer cancel()
	c, err := postgres.Run(ctx, Image,
		postgres.WithDatabase(user), postgres.WithUsername(user), postgres.WithPassword(password),
		postgres.BasicWaitStrategies(),
	)
	if err != nil {
		startErr = fmt.Errorf("starting %s (is Docker running?): %w", Image, err)
		return
	}
	host, err := c.Host(ctx)
	if err != nil {
		startErr = err
		return
	}
	port, err := c.MappedPort(ctx, "5432/tcp")
	if err != nil {
		startErr = err
		return
	}
	hostPort = net.JoinHostPort(host, port.Port())
}

// New creates a new, empty database for t and returns its URL, without the password, and the
// password: the way the server's configuration gives them (SPEC §14.2).
func New(t testing.TB) (url, pw string) {
	t.Helper()
	once.Do(start)
	if startErr != nil {
		t.Fatal(startErr)
	}

	name := "test_" + strings.ToLower(rand.Text()[:12]) // PostgreSQL folds unquoted names to lower case
	admin := adminConn(t)
	defer admin.Close(context.Background())
	if _, err := admin.Exec(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatalf("creating database %s: %v", name, err)
	}
	t.Cleanup(func() {
		admin := adminConn(t)
		defer admin.Close(context.Background())
		if _, err := admin.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("dropping database %s: %v", name, err)
		}
	})
	return "postgres://" + user + "@" + hostPort + "/" + name + "?sslmode=disable", password
}

// adminConn connects to the container's own database, to create and drop the tests' databases.
func adminConn(t testing.TB) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(),
		"postgres://"+user+":"+password+"@"+hostPort+"/"+user+"?sslmode=disable")
	if err != nil {
		t.Fatalf("connecting to the test PostgreSQL: %v", err)
	}
	return conn
}
