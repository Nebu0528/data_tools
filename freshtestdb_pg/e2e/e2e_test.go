package e2e

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/testutil"
)

// TestHelperProcess isn't a real test: it's the fake "user command" the tests run as a
// child process (see testutil.HelperProcess). It does nothing in a normal test run.
func TestHelperProcess(t *testing.T) { testutil.HelperProcess() }

// TestEndToEnd drives the real binary the way a user would: a project folder with
// migrations, a seed and a freshtestdb.yaml, and no flags at all.
func TestEndToEnd(t *testing.T) {
	server := testutil.TestServer(t)
	bin := testutil.BuildBinary(t)

	// A project folder named "e2eapp", so the project name (and database names) are predictable.
	dir := filepath.Join(t.TempDir(), "e2eapp")
	if err := os.MkdirAll(filepath.Join(dir, "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"migrations/001_create_users.sql", "migrations/002_add_email.sql", "seed.sql"} {
		testutil.CopyFile(t, testutil.Testdata("basic", f), filepath.Join(dir, f))
	}
	yaml := "server: " + server + "\nmigrations: ./migrations\nseed: ./seed.sql\n"
	if err := os.WriteFile(filepath.Join(dir, "freshtestdb.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}

	// run executes the binary inside the project folder and captures stdout and stderr separately.
	// The "user's command" is this test binary acting as TestHelperProcess: it checks the
	// seeded row is there (exit 4 if not), then exits with the given code.
	run := func(args []string, helperExit string) (stdout, stderr string, code int) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "HELPER_MODE=1", "HELPER_CHECK_SEED=1", "HELPER_EXIT="+helperExit)
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		cmd.Run() // a non-zero exit is expected in some steps; the code is checked below
		// stdout belongs to the user's command (or is clean/version's actual output):
		// none of our "freshtestdb_pg:" log lines may ever appear there, in any step.
		if strings.Contains(out.String(), "freshtestdb_pg:") {
			t.Errorf("%v: freshtestdb_pg logged to stdout:\n%s", args, out.String())
		}
		return out.String(), errOut.String(), cmd.ProcessState.ExitCode()
	}
	child := []string{"run", "--", os.Args[0], "-test.run=^TestHelperProcess$"}

	// 1. First run: builds the template from the yaml settings; the command sees the
	//    seeded row; its exit code (7) comes straight through.
	out, errOut, code := run(child, "7")
	if code != 7 {
		t.Fatalf("exit code = %d, want 7 (4 = seed row missing)\nstderr:\n%s", code, errOut)
	}
	if !strings.Contains(errOut, "building template freshtestdb_e2eapp_tpl_") {
		t.Errorf("first run did not build a template:\n%s", errOut)
	}
	if !strings.HasPrefix(out, "child connected to freshtestdb_e2eapp_") {
		t.Errorf("command did not get a fresh copy; stdout:\n%s", out)
	}

	// 2. Second run: reuses the template.
	_, errOut, code = run(child, "0")
	if code != 0 || !strings.Contains(errOut, "using template freshtestdb_e2eapp_tpl_") {
		t.Errorf("second run: exit %d, stderr:\n%s", code, errOut)
	}
	testutil.AssertNoCopiesLeft(t, server, "e2eapp")

	// 3. clean --templates removes this project's template, and says so on stdout.
	out, _, code = run([]string{"clean", "--templates"}, "0")
	if code != 0 || !strings.Contains(out, "removed freshtestdb_e2eapp_tpl_") {
		t.Errorf("clean: exit %d, stdout:\n%s", code, out)
	}

	// 4. version prints the tool name and a version.
	out, _, _ = run([]string{"version"}, "0")
	if !strings.HasPrefix(out, "freshtestdb_pg ") {
		t.Errorf("version printed %q", out)
	}
}

// TestRunCleansUpOnSignal starts `freshtestdb_pg run -- sleep 30`, waits until the command is
// running, then sends a signal the way a terminal (Ctrl-C) or CI (SIGTERM) would.
func TestRunCleansUpOnSignal(t *testing.T) {
	server := testutil.TestServer(t)
	bin := testutil.BuildBinary(t)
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
			// The command writes a "ready" file once it runs, then becomes `sleep` (exec), so
			// the test signals only after freshtestdb_pg is already forwarding signals.
			ready := filepath.Join(t.TempDir(), "ready")
			cmd := exec.Command(bin, "run", "--server", server, "--", "sh", "-c", "touch "+ready+"; exec sleep 30")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // its own group, like a terminal job
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			waitForFile(t, ready)

			target := cmd.Process.Pid
			if c.toGroup {
				target = -target // a negative pid means "every process in this group"
			}
			syscall.Kill(target, c.sig)
			cmd.Wait()

			if got := cmd.ProcessState.ExitCode(); got != c.want {
				t.Errorf("exit code = %d, want %d", got, c.want)
			}
			testutil.AssertNoCopiesLeft(t, server, testutil.ProjectOfCwd())
		})
	}
}

// waitForFile polls until path exists, for up to 10 seconds.
func waitForFile(t *testing.T, path string) {
	t.Helper()
	for range 200 {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s never appeared", path)
}

// The password must never appear in anything we print: not in errors, not in -h.
// This runs the real binary and checks everything it outputs. No database needed.
func TestNoPasswordInOutput(t *testing.T) {
	bin := testutil.BuildBinary(t)
	// Port 1 refuses connections, so this fails fast at "connect to server".
	out, _ := exec.Command(bin, "run", "--server", "postgres://u:s3cret@127.0.0.1:1/db", "--", "true").CombinedOutput()
	help := exec.Command(bin, "run", "-h")
	help.Env = append(os.Environ(), "FRESHTESTDB_SERVER=postgres://u:s3cret@127.0.0.1:1/db")
	helpOut, _ := help.CombinedOutput()

	for what, text := range map[string][]byte{"error output": out, "help output": helpOut} {
		if strings.Contains(string(text), "s3cret") {
			t.Errorf("%s contains the password:\n%s", what, text)
		}
	}
}

// TestSignalDuringSetup sends SIGTERM while the template is still being built (a slow
// migrate_cmd), before the user's command has started: freshtestdb_pg must still exit
// 143 (not 130, the Ctrl-C code), never start the command, and leave nothing behind.
func TestSignalDuringSetup(t *testing.T) {
	server := testutil.TestServer(t)
	bin := testutil.BuildBinary(t)
	ready := filepath.Join(t.TempDir(), "ready")
	started := filepath.Join(t.TempDir(), "command-started")

	cmd := exec.Command(bin, "run", "--server", server,
		"--migrate-cmd", "touch "+ready+"; sleep 30", // a migration tool that takes a long time
		"--", "touch", started)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitForFile(t, ready) // the template build is in progress
	cmd.Process.Signal(syscall.SIGTERM)
	cmd.Wait()

	if got := cmd.ProcessState.ExitCode(); got != 143 {
		t.Errorf("exit code = %d, want 143", got)
	}
	if _, err := os.Stat(started); err == nil {
		t.Error("the user's command ran even though setup was interrupted")
	}
	testutil.AssertNoCopiesLeft(t, server, testutil.ProjectOfCwd()) // includes the half-built template
}
