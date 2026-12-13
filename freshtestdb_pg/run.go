package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

// runCmd implements `freshtestdb_pg run [--server URL] -- <command> [args...]`.
// It has a named result (code) so the deferred cleanup can change it if dropping the copy fails.
func runCmd(args []string) (code int) {
	// All flag parsing and checking lives in loadConfig (config.go).
	cfg, command, err := loadConfig(flag.NewFlagSet("run", flag.ContinueOnError), args, true)
	if errors.Is(err, flag.ErrHelp) {
		return 0 // `freshtestdb_pg run -h` printed help: that's success, not an error
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "freshtestdb_pg:", err)
		return exitOwnError
	}

	// Catch Ctrl-C (SIGINT) and SIGTERM for the whole run, so freshtestdb_pg is never
	// killed halfway and always gets to clean up. ctx is cancelled when one arrives,
	// which stops a template build or copy that's in progress.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	tpl, built, err := ensureTemplate(ctx, cfg)
	if err != nil {
		return fail(ctx, err)
	}
	if !built {
		fmt.Fprintln(os.Stderr, "freshtestdb_pg: using template", tpl) // shows reuse in the logs
	}

	name := copyName(cfg.Project)
	// From here on, always drop the copy, even if creating it was interrupted halfway.
	// The defer runs when runCmd returns, whatever path it takes.
	defer func() {
		cctx, cancel := cleanupContext()
		defer cancel()
		if err := dropDatabase(cctx, cfg.Server, name); err != nil {
			fmt.Fprintln(os.Stderr, "freshtestdb_pg:", err)
			if code == 0 {
				code = exitOwnError // tests passed, but we left a database behind: don't report success
			}
		}
	}()

	if err := copyDatabase(ctx, cfg.Server, tpl, name); err != nil {
		return fail(ctx, err)
	}
	// Record who made this copy, so `clean` can tell a leftover from one still in use.
	if err := markCreated(ctx, cfg.Server, name, "copy"); err != nil {
		return fail(ctx, err)
	}
	childURL, err := withDatabase(cfg.Server, name)
	if err != nil {
		return fail(ctx, err)
	}
	return runChild(command, childURL, name, cfg.Env)
}

// fail prints an error and picks the exit code: 130 if the user interrupted us
// (shell convention for Ctrl-C), otherwise 125 for freshtestdb_pg's own failure.
func fail(ctx context.Context, err error) int {
	if ctx.Err() != nil {
		fmt.Fprintln(os.Stderr, "freshtestdb_pg: interrupted, cleaned up")
		return 130
	}
	fmt.Fprintln(os.Stderr, "freshtestdb_pg:", err)
	return exitOwnError
}

// cleanupContext is used for dropping databases. It ignores Ctrl-C (the run may
// already have been interrupted) but gives up after 30 seconds if the server is unreachable.
func cleanupContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 30*time.Second)
}

// runChild runs the user's command with the fresh database in its environment,
// sharing our stdin/stdout/stderr, and returns its exit code.
func runChild(command []string, dbURL, dbName, envName string) int {
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), envName+"="+dbURL, "FRESHTESTDB_DATABASE="+dbName)
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "freshtestdb_pg: could not start command:", err)
		return exitOwnError // e.g. command not found
	}

	// Forward SIGTERM and SIGHUP: these are usually sent to freshtestdb_pg alone
	// (a CI timeout, `kill <pid>`), so the child wouldn't otherwise know to stop.
	// SIGINT is NOT forwarded: Ctrl-C in a terminal already reaches the child directly,
	// and a second one makes tools like pytest abort their own cleanup.
	fwd := make(chan os.Signal, 1)
	signal.Notify(fwd, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for sig := range fwd {
			cmd.Process.Signal(sig)
		}
	}()
	defer func() { signal.Stop(fwd); close(fwd) }() // stop listening, then end the goroutine

	return exitCode(cmd.Wait())
}

// exitCode turns the child's result into our exit code, following shell conventions.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		fmt.Fprintln(os.Stderr, "freshtestdb_pg:", err)
		return exitOwnError
	}
	// Killed by a signal: report 128 + signal number, as shells do (Ctrl-C → 130, SIGTERM → 143).
	if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return exitErr.ExitCode() // the command ran and failed: pass its code through
}

// createDatabase connects to the server's maintenance database and creates an empty one.
func createDatabase(ctx context.Context, server, name string) error {
	return execOnServer(ctx, server, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize())
}

// copyDatabase clones the template into a new database. Postgres copies the files
// directly instead of re-running any SQL, which is where the speed comes from.
func copyDatabase(ctx context.Context, server, template, name string) error {
	return execOnServer(ctx, server, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()+
		" TEMPLATE "+pgx.Identifier{template}.Sanitize())
}

// dropDatabase removes the copy. WITH (FORCE) (Postgres 13+) disconnects anything
// still connected, e.g. a test that crashed without closing its connection.
func dropDatabase(ctx context.Context, server, name string) error {
	return execOnServer(ctx, server, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
}

// execOnServer opens a short-lived connection, runs one statement and closes it.
// CREATE and DROP DATABASE can't run inside a transaction, so a plain connection is used.
func execOnServer(ctx context.Context, server, sql string) error {
	conn, err := pgx.Connect(ctx, server)
	if err != nil {
		return fmt.Errorf("connect to server: %w", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, sql); err != nil {
		return fmt.Errorf("%s: %w", sql, err)
	}
	return nil
}

// withDatabase returns the server URL with its database name swapped,
// e.g. postgres://u:p@host:5432/postgres → postgres://u:p@host:5432/freshtestdb_app_1a2b3c4d.
func withDatabase(server, name string) (string, error) {
	u, err := url.Parse(server)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return "", fmt.Errorf("server must be a postgres:// URL")
	}
	u.Path = "/" + name
	return u.String(), nil
}

// randHex returns 8 random hex characters. Shared by copy and build names.
func randHex() string {
	b := make([]byte, 4)
	rand.Read(b) // never fails in Go 1.24+
	return hex.EncodeToString(b)
}

// copyName builds a unique copy name: freshtestdb_<project>_<8 random hex chars>.
func copyName(project string) string { return "freshtestdb_" + project + "_" + randHex() }
