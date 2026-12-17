package cli

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/config"
	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/pgdb"
	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/template"
	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/testutil"
)

// makeLeftover creates an empty database with a given creator note, as if a run had
// made it and then been killed. comment "" means no note at all.
func makeLeftover(t *testing.T, server, name, comment string) {
	t.Helper()
	ctx := context.Background()
	if err := pgdb.CreateDatabase(ctx, server, name); err != nil {
		t.Fatal(err)
	}
	if comment != "" {
		pgdb.ExecOnServer(ctx, server, fmt.Sprintf("COMMENT ON DATABASE %q IS '%s'", name, comment))
	}
	t.Cleanup(func() { pgdb.DropDatabase(ctx, server, name) })
}

func TestClean(t *testing.T) {
	server := testutil.TestServer(t)
	ctx := context.Background()
	host := pgdb.MachineFingerprint() // the same fingerprint markCreated writes
	old := time.Now().Add(-2 * time.Hour).UnixMilli()

	makeLeftover(t, server, "freshtestdb_cleantest_aaaaaaaa", fmt.Sprintf("freshtestdb copy %d %s %d", old, host, 999999))       // dead process here
	makeLeftover(t, server, "freshtestdb_cleantest_bbbbbbbb", fmt.Sprintf("freshtestdb copy %d %s %d", old, host, os.Getpid()))  // still running (us)
	makeLeftover(t, server, "freshtestdb_cleantest_cccccccc", fmt.Sprintf("freshtestdb copy %d %s %d", old, "other-machine", 1)) // other machine
	makeLeftover(t, server, "freshtestdb_cleantest_v2_dddddddd", "")                                                             // another project
	makeLeftover(t, server, "cleantest_other_db", "")                                                                            // not ours at all

	exists := func(name string) bool { ok, _ := pgdb.DatabaseExists(ctx, server, name); return ok }

	// Default: only the provably dead one goes.
	cleanCmd([]string{"--server", server, "--project", "cleantest"})
	if exists("freshtestdb_cleantest_aaaaaaaa") {
		t.Error("leftover from a dead process was not removed")
	}
	if !exists("freshtestdb_cleantest_bbbbbbbb") || !exists("freshtestdb_cleantest_cccccccc") {
		t.Error("a copy that may be in use was removed without --older-than")
	}

	// --older-than: old ones go too, whoever made them.
	cleanCmd([]string{"--server", server, "--project", "cleantest", "--older-than", "1h"})
	if exists("freshtestdb_cleantest_bbbbbbbb") || exists("freshtestdb_cleantest_cccccccc") {
		t.Error("--older-than 1h did not remove 2-hour-old copies")
	}

	// Never touched: another project's database, and a database that isn't ours.
	if !exists("freshtestdb_cleantest_v2_dddddddd") || !exists("cleantest_other_db") {
		t.Error("clean removed a database outside this project")
	}
}

func TestCleanTemplates(t *testing.T) {
	server := testutil.TestServer(t)
	ctx := context.Background()
	migrations, seed := testutil.WriteProject(t)
	tpl, _, err := template.Ensure(ctx, config.Config{Server: server, Project: "cleantpltest", Migrations: migrations, Seed: seed})
	if err != nil {
		t.Fatal(err)
	}
	cleanCmd([]string{"--server", server, "--project", "cleantpltest"})
	if ok, _ := pgdb.DatabaseExists(ctx, server, tpl); !ok {
		t.Error("template removed without --templates")
	}
	cleanCmd([]string{"--server", server, "--project", "cleantpltest", "--templates"})
	if ok, _ := pgdb.DatabaseExists(ctx, server, tpl); ok {
		t.Error("--templates did not remove the template")
	}
}
