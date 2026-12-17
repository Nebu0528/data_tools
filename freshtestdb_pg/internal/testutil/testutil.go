// Package testutil holds helpers shared by freshtestdb_pg's tests: the test
// Postgres server, the sample project in testdata/, counting leftover copies,
// and building the binary. Only test code imports it.
package testutil

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/config"
	"github.com/jackc/pgx/v5"
)

// moduleRoot is the freshtestdb_pg folder (the one with go.mod), found from this file's
// own location, so helpers work no matter which package's folder a test runs in.
var moduleRoot = func() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..")
}()

// Testdata returns the path of a file or folder under the module's testdata/,
// e.g. Testdata("broken", "migrations").
func Testdata(parts ...string) string {
	return filepath.Join(append([]string{moduleRoot, "testdata"}, parts...)...)
}

// TestServer returns the Docker Postgres URL, or skips the test if it isn't set,
// so `go test ./...` always works, even without Docker.
func TestServer(tb testing.TB) string {
	tb.Helper()
	s := os.Getenv("FRESHTESTDB_TEST_SERVER")
	if s == "" {
		tb.Skip("FRESHTESTDB_TEST_SERVER not set")
	}
	return s
}

// CountCopies counts one project's copies and half-built databases on the server.
// Templates are left out: they stay on purpose. It counts only this project's,
// because go test runs packages in parallel against the same server, and another
// package's test may legitimately have a copy open at the same moment.
func CountCopies(tb testing.TB, server, project string) int {
	tb.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, server)
	if err != nil {
		tb.Fatal(err)
	}
	defer conn.Close(ctx)
	// In LIKE patterns "_" means "any character", so the name's underscores are escaped.
	pattern := `freshtestdb\_` + strings.ReplaceAll(project, "_", `\_`) + `\_%`
	var n int
	conn.QueryRow(ctx, `select count(*) from pg_database where datname like $1 and not datistemplate`, pattern).Scan(&n)
	return n
}

// AssertNoCopiesLeft checks none of this project's copies survived the run.
func AssertNoCopiesLeft(tb testing.TB, server, project string) {
	tb.Helper()
	if n := CountCopies(tb, server, project); n != 0 {
		tb.Errorf("%d freshtestdb_%s_ databases left behind", n, project)
	}
}

// ProjectOfCwd is the project name freshtestdb_pg uses when run in the test's current
// folder without --project: the folder name, cleaned up the same way the tool does it.
func ProjectOfCwd() string {
	dir, _ := os.Getwd()
	return config.SanitizeProject(filepath.Base(dir))
}

// InTempDir runs the test in an empty folder, optionally with a freshtestdb.yaml.
func InTempDir(t *testing.T, yamlText string) {
	t.Helper()
	t.Chdir(t.TempDir())
	if yamlText != "" {
		if err := os.WriteFile("freshtestdb.yaml", []byte(yamlText), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// WriteProject copies testdata/basic into a temp folder that the test can freely edit.
func WriteProject(tb testing.TB) (migrations, seed string) {
	tb.Helper()
	dir := tb.TempDir()
	migrations = filepath.Join(dir, "migrations")
	if err := os.Mkdir(migrations, 0o755); err != nil {
		tb.Fatal(err)
	}
	for _, f := range []string{"001_create_users.sql", "002_add_email.sql"} {
		CopyFile(tb, Testdata("basic", "migrations", f), filepath.Join(migrations, f))
	}
	seed = filepath.Join(dir, "seed.sql")
	CopyFile(tb, Testdata("basic", "seed.sql"), seed)
	return migrations, seed
}

// CopyFile copies one file, failing the test on any error.
func CopyFile(tb testing.TB, from, to string) {
	tb.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(to, data, 0o644); err != nil {
		tb.Fatal(err)
	}
}

// BuildBinary compiles freshtestdb_pg into a temp folder and returns its path. Tests that
// send signals need a real separate process: signalling the test process would kill it.
func BuildBinary(tb testing.TB) string {
	tb.Helper()
	bin := filepath.Join(tb.TempDir(), "freshtestdb_pg")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Dir = moduleRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		tb.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

// HelperProcess is the body of each package's TestHelperProcess: a fake "user command".
// Tests re-run their own test binary as the child process, so they don't depend on psql.
// It connects to DATABASE_URL and then, depending on environment variables:
//   - HELPER_MIGRATE: runs that SQL and exits (acting as a migration tool)
//   - otherwise prints the database name, optionally checks the seeded row
//     (HELPER_CHECK_SEED=1, exit 4 if missing), and exits with HELPER_EXIT.
//
// Outside a child run (HELPER_MODE unset) it returns immediately.
func HelperProcess() {
	if os.Getenv("HELPER_MODE") != "1" {
		return
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		os.Exit(99) // couldn't reach the fresh database
	}
	// Acting as a migration tool: run the SQL in HELPER_MIGRATE, then exit.
	if sql := os.Getenv("HELPER_MIGRATE"); sql != "" {
		if _, err := conn.Exec(ctx, sql); err != nil {
			os.Exit(98)
		}
		os.Exit(0)
	}
	var db string
	conn.QueryRow(ctx, "select current_database()").Scan(&db)
	os.Stdout.WriteString("child connected to " + db + "\n")
	// Optionally check the seeded row exists (exit 4 if not).
	if os.Getenv("HELPER_CHECK_SEED") == "1" {
		var n int
		conn.QueryRow(ctx, "select count(*) from users where name = 'alice'").Scan(&n)
		if n != 1 {
			os.Exit(4)
		}
	}
	conn.Close(ctx)
	code, _ := strconv.Atoi(os.Getenv("HELPER_EXIT"))
	os.Exit(code)
}
