package cli

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/config"
	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/pgdb"
	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/template"
	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/testutil"
)

// TestHelperProcess isn't a real test: it's the fake "user command" the tests run as a
// child process (see testutil.HelperProcess). It does nothing in a normal test run.
func TestHelperProcess(t *testing.T) { testutil.HelperProcess() }

func TestRunPassesDatabaseAndExitCode(t *testing.T) {
	server := testutil.TestServer(t)
	for _, want := range []int{0, 3} {
		t.Setenv("HELPER_MODE", "1")
		t.Setenv("HELPER_EXIT", strconv.Itoa(want))
		// Child = this test binary running only TestHelperProcess.
		got := runCmd([]string{"--server", server, "--", os.Args[0], "-test.run=^TestHelperProcess$"})
		if got != want {
			t.Errorf("exit code = %d, want %d", got, want)
		}
	}
	testutil.AssertNoCopiesLeft(t, server, testutil.ProjectOfCwd())
}

func TestRunCommandNotFound(t *testing.T) {
	server := testutil.TestServer(t)
	if got := runCmd([]string{"--server", server, "--", "no-such-command-xyz"}); got != exitOwnError {
		t.Errorf("exit code = %d, want %d", got, exitOwnError)
	}
	testutil.AssertNoCopiesLeft(t, server, testutil.ProjectOfCwd())
}

// Integration: this test binary stands in for a migration tool (like alembic). As
// migrate_cmd, it creates the users table; then the seed runs; then the child checks
// the seeded row. HELPER_MIGRATE is set inside the command string so only the
// migrate step sees it, not the child.
func TestMigrateCmd(t *testing.T) {
	server := testutil.TestServer(t)
	_, seed := testutil.WriteProject(t)
	migrate := fmt.Sprintf(`HELPER_MODE=1 HELPER_MIGRATE='create table users (id serial primary key, name text not null, email text)' %q -test.run='^TestHelperProcess$'`, os.Args[0])

	t.Setenv("HELPER_MODE", "1")
	t.Setenv("HELPER_CHECK_SEED", "1")
	t.Setenv("HELPER_EXIT", "0")
	got := runCmd([]string{"--server", server, "--project", "migratecmdtest",
		"--migrate-cmd", migrate, "--seed", seed, "--", os.Args[0], "-test.run=^TestHelperProcess$"})
	if got != 0 {
		t.Errorf("exit code = %d, want 0", got)
	}
	hash, _, _ := template.Hash(config.Config{MigrateCmd: migrate, Seed: seed})
	t.Cleanup(func() { pgdb.DropTemplate(context.Background(), server, "freshtestdb_migratecmdtest_tpl_"+hash) })
}

// TestRunBrokenMigration: a broken migration makes run exit 125 and leaves nothing behind.
func TestRunBrokenMigration(t *testing.T) {
	server := testutil.TestServer(t)
	if got := runCmd([]string{"--server", server, "--migrations", testutil.Testdata("broken", "migrations"), "--", "true"}); got != exitOwnError {
		t.Errorf("exit code = %d, want %d", got, exitOwnError)
	}
	testutil.AssertNoCopiesLeft(t, server, testutil.ProjectOfCwd()) // also counts _build_ databases, since they aren't templates
}
