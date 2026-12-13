package main

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"
)

// makeLeftover creates an empty database with a given creator note, as if a run had
// made it and then been killed. comment "" means no note at all.
func makeLeftover(t *testing.T, server, name, comment string) {
	t.Helper()
	ctx := context.Background()
	if err := createDatabase(ctx, server, name); err != nil {
		t.Fatal(err)
	}
	if comment != "" {
		execOnServer(ctx, server, fmt.Sprintf("COMMENT ON DATABASE %q IS '%s'", name, comment))
	}
	t.Cleanup(func() { dropDatabase(ctx, server, name) })
}

func TestClean(t *testing.T) {
	server := testServer(t)
	ctx := context.Background()
	host := hostname() // the same fingerprint markCreated writes
	old := time.Now().Add(-2 * time.Hour).UnixMilli()

	makeLeftover(t, server, "freshtestdb_cleantest_aaaaaaaa", fmt.Sprintf("freshtestdb copy %d %s %d", old, host, 999999))       // dead process here
	makeLeftover(t, server, "freshtestdb_cleantest_bbbbbbbb", fmt.Sprintf("freshtestdb copy %d %s %d", old, host, os.Getpid()))  // still running (us)
	makeLeftover(t, server, "freshtestdb_cleantest_cccccccc", fmt.Sprintf("freshtestdb copy %d %s %d", old, "other-machine", 1)) // other machine
	makeLeftover(t, server, "freshtestdb_cleantest_v2_dddddddd", "")                                                             // another project
	makeLeftover(t, server, "cleantest_other_db", "")                                                                            // not ours at all

	exists := func(name string) bool { ok, _ := databaseExists(ctx, server, name); return ok }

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
	server := testServer(t)
	ctx := context.Background()
	migrations, seed := writeProject(t)
	tpl, _, err := ensureTemplate(ctx, config{Server: server, Project: "cleantpltest", Migrations: migrations, Seed: seed})
	if err != nil {
		t.Fatal(err)
	}
	cleanCmd([]string{"--server", server, "--project", "cleantpltest"})
	if ok, _ := databaseExists(ctx, server, tpl); !ok {
		t.Error("template removed without --templates")
	}
	cleanCmd([]string{"--server", server, "--project", "cleantpltest", "--templates"})
	if ok, _ := databaseExists(ctx, server, tpl); ok {
		t.Error("--templates did not remove the template")
	}
}
