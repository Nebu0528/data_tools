package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// testServer returns the Docker Postgres URL, or skips the test if it isn't set,
// so `go test ./...` always works, even without Docker.
func testServer(t *testing.T) string {
	t.Helper()
	s := os.Getenv("FRESHTESTDB_TEST_SERVER")
	if s == "" {
		t.Skip("FRESHTESTDB_TEST_SERVER not set")
	}
	return s
}

// TestHelperProcess isn't a real test. It's a fake "user command": the tests
// re-run this test binary as the child process so they don't depend on psql.
// It connects to DATABASE_URL, prints the database name, and exits with HELPER_EXIT.
func TestHelperProcess(t *testing.T) {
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

func TestRunPassesDatabaseAndExitCode(t *testing.T) {
	server := testServer(t)
	for _, want := range []int{0, 3} {
		t.Setenv("HELPER_MODE", "1")
		t.Setenv("HELPER_EXIT", strconv.Itoa(want))
		// Child = this test binary running only TestHelperProcess.
		got := runCmd([]string{"--server", server, "--", os.Args[0], "-test.run=^TestHelperProcess$"})
		if got != want {
			t.Errorf("exit code = %d, want %d", got, want)
		}
	}
	assertNoCopiesLeft(t, server)
}

func TestRunCommandNotFound(t *testing.T) {
	server := testServer(t)
	if got := runCmd([]string{"--server", server, "--", "no-such-command-xyz"}); got != exitOwnError {
		t.Errorf("exit code = %d, want %d", got, exitOwnError)
	}
	assertNoCopiesLeft(t, server)
}

// countCopies counts freshtestdb_ copies and half-built databases on the server.
// Templates are left out: they stay on purpose.
func countCopies(t *testing.T, server string) int {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var n int
	conn.QueryRow(ctx, `select count(*) from pg_database where datname like 'freshtestdb\_%' and not datistemplate`).Scan(&n)
	return n
}

// assertNoCopiesLeft checks no freshtestdb_ copy survived the run.
func assertNoCopiesLeft(t *testing.T, server string) {
	t.Helper()
	if n := countCopies(t, server); n != 0 {
		t.Errorf("%d freshtestdb_ databases left behind", n)
	}
}

func TestWithDatabase(t *testing.T) {
	got, err := withDatabase("postgres://u:p@h:5432/postgres?sslmode=disable", "freshtestdb_x_1")
	if err != nil || !strings.HasSuffix(got, "/freshtestdb_x_1?sslmode=disable") {
		t.Errorf("got %s, %v", got, err) // query options like sslmode must be kept
	}
}

// buildBinary compiles freshtestdb_pg into a temp folder. The signal tests need a real
// separate process: sending Ctrl-C to the test process itself would kill the test runner.
func buildBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "freshtestdb_pg")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

// TestRunCleansUpOnSignal starts `freshtestdb_pg run -- sleep 30`, waits until the copy exists,
// then sends a signal the way a terminal (Ctrl-C) or CI (SIGTERM) would.
func TestRunCleansUpOnSignal(t *testing.T) {
	server := testServer(t)
	bin := buildBinary(t)
	cases := []struct {
		name    string
		sig     syscall.Signal
		toGroup bool // true: send to the whole process group, like a terminal does on Ctrl-C
		want    int
	}{
		{"ctrl-c in terminal", syscall.SIGINT, true, 130},
		{"sigterm from CI", syscall.SIGTERM, false, 143},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cmd := exec.Command(bin, "run", "--server", server, "--", "sleep", "30")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // its own group, like a terminal job
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			waitForCopy(t, server)

			target := cmd.Process.Pid
			if c.toGroup {
				target = -target // a negative pid means "every process in this group"
			}
			syscall.Kill(target, c.sig)
			cmd.Wait()

			if got := cmd.ProcessState.ExitCode(); got != c.want {
				t.Errorf("exit code = %d, want %d", got, c.want)
			}
			assertNoCopiesLeft(t, server)
		})
	}
}

// waitForCopy polls until a copy database exists (the child is running), for up to 10 seconds.
func waitForCopy(t *testing.T, server string) {
	t.Helper()
	for range 200 {
		if countCopies(t, server) > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("copy database never appeared")
}
