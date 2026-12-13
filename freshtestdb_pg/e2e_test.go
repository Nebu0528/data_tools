package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestEndToEnd drives the real binary the way a user would: a project folder with
// migrations, a seed and a freshtestdb.yaml, and no flags at all.
func TestEndToEnd(t *testing.T) {
	server := testServer(t)
	bin := buildBinary(t)

	// A project folder named "e2eapp", so the project name (and database names) are predictable.
	dir := filepath.Join(t.TempDir(), "e2eapp")
	if err := os.MkdirAll(filepath.Join(dir, "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"migrations/001_create_users.sql", "migrations/002_add_email.sql", "seed.sql"} {
		copyFile(t, filepath.Join("testdata/basic", f), filepath.Join(dir, f))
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
	assertNoCopiesLeft(t, server)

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
