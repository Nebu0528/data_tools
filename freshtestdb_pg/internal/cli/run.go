package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"sync/atomic"
	"syscall"

	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/config"
	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/pgdb"
	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/template"
)

// runCmd implements `freshtestdb_pg run [--server URL] -- <command> [args...]`.
// It has a named result (code) so the deferred cleanup can change it if dropping the copy fails.
func runCmd(args []string) (code int) {
	// All flag parsing and checking lives in config.Load.
	cfg, command, err := config.Load(flag.NewFlagSet("run", flag.ContinueOnError), args, true)
	if errors.Is(err, flag.ErrHelp) {
		return 0 // `freshtestdb_pg run -h` printed help: that's success, not an error
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "freshtestdb_pg:", err)
		return exitOwnError
	}

	// Catch Ctrl-C (SIGINT) and SIGTERM for the whole run, so freshtestdb_pg is never
	// killed halfway and always gets to clean up. ctx is cancelled when one arrives,
	// which stops a template build or copy that's in progress; got records which one,
	// so the exit code says what happened (130 for Ctrl-C, 143 for SIGTERM).
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigs)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var got atomic.Value // the first signal that arrived, if any (always a syscall.Signal)
	go func() {
		select {
		case s := <-sigs:
			got.Store(s)
			cancel()
		case <-ctx.Done(): // the run finished normally: stop waiting
		}
	}()

	tpl, built, err := template.Ensure(ctx, cfg)
	if err != nil {
		return fail(&got, err)
	}
	if !built {
		fmt.Fprintln(os.Stderr, "freshtestdb_pg: using template", tpl) // shows reuse in the logs
	}

	name := copyName(cfg.Project)
	// From here on, always drop the copy, even if creating it was interrupted halfway.
	// The defer runs when runCmd returns, whatever path it takes.
	defer func() {
		cctx, cancel := pgdb.CleanupContext()
		defer cancel()
		if err := pgdb.DropDatabase(cctx, cfg.Server, name); err != nil {
			fmt.Fprintln(os.Stderr, "freshtestdb_pg:", err)
			if code == 0 {
				code = exitOwnError // tests passed, but we left a database behind: don't report success
			}
		}
	}()

	if err := pgdb.CopyDatabase(ctx, cfg.Server, tpl, name); err != nil {
		return fail(&got, err)
	}
	// Record who made this copy, so `clean` can tell a leftover from one still in use.
	if err := pgdb.MarkCreated(ctx, cfg.Server, name, "copy"); err != nil {
		return fail(&got, err)
	}
	childURL, err := pgdb.WithDatabase(cfg.Server, name)
	if err != nil {
		return fail(&got, err)
	}
	return runChild(command, childURL, name, cfg.Env, &got)
}

// fail prints an error and picks the exit code: 128 + the signal number if a signal
// interrupted us (130 for Ctrl-C, 143 for SIGTERM, as shells do), otherwise 125
// for freshtestdb_pg's own failure.
func fail(got *atomic.Value, err error) int {
	if code, ok := signalCode(got); ok {
		fmt.Fprintln(os.Stderr, "freshtestdb_pg: interrupted, cleaned up")
		return code
	}
	fmt.Fprintln(os.Stderr, "freshtestdb_pg:", err)
	return exitOwnError
}

// signalCode reports 128 + the number of the signal that interrupted the run, if any.
func signalCode(got *atomic.Value) (int, bool) {
	s, ok := got.Load().(syscall.Signal)
	return 128 + int(s), ok
}

// runChild runs the user's command with the fresh database in its environment,
// sharing our stdin/stdout/stderr, and returns its exit code.
func runChild(command []string, dbURL, dbName, envName string, got *atomic.Value) int {
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), envName+"="+dbURL, "FRESHTESTDB_DATABASE="+dbName)

	// Forward SIGTERM and SIGHUP: these are usually sent to freshtestdb_pg alone
	// (a CI timeout, `kill <pid>`), so the child wouldn't otherwise know to stop.
	// SIGINT is NOT forwarded: Ctrl-C in a terminal already reaches the child directly,
	// and a second one makes tools like pytest abort their own cleanup.
	// Listen *before* starting the command: a signal that arrives in between is held
	// in fwd and forwarded the moment the command exists, instead of being lost.
	fwd := make(chan os.Signal, 1)
	signal.Notify(fwd, syscall.SIGTERM, syscall.SIGHUP)
	defer func() { signal.Stop(fwd); close(fwd) }() // stop listening, then end the goroutine

	// Interrupted after setup but before this point? Then don't start the command at all.
	if code, ok := signalCode(got); ok {
		fmt.Fprintln(os.Stderr, "freshtestdb_pg: interrupted, cleaned up")
		return code
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "freshtestdb_pg: could not start command:", err)
		return exitOwnError // e.g. command not found
	}
	go func() {
		for sig := range fwd {
			cmd.Process.Signal(sig)
		}
	}()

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

// copyName builds a unique copy name: freshtestdb_<project>_<8 random hex chars>.
func copyName(project string) string { return "freshtestdb_" + project + "_" + pgdb.RandHex() }
