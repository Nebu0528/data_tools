package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// writeProject copies testdata/basic into a temp folder that the test can freely edit.
func writeProject(t *testing.T) (migrations, seed string) {
	t.Helper()
	dir := t.TempDir()
	migrations = filepath.Join(dir, "migrations")
	if err := os.Mkdir(migrations, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"001_create_users.sql", "002_add_email.sql"} {
		copyFile(t, filepath.Join("testdata/basic/migrations", f), filepath.Join(migrations, f))
	}
	seed = filepath.Join(dir, "seed.sql")
	copyFile(t, "testdata/basic/seed.sql", seed)
	return migrations, seed
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// Unit test, no database: the hash must be stable and must change when any input changes.
func TestTemplateHash(t *testing.T) {
	migrations, seed := writeProject(t)
	h1, files, err := templateHash(config{Migrations: migrations, Seed: seed})
	if err != nil || len(files) != 2 {
		t.Fatalf("hash: %v, files: %v", err, files)
	}
	if h2, _, _ := templateHash(config{Migrations: migrations, Seed: seed}); h2 != h1 {
		t.Error("same inputs gave a different hash")
	}

	os.WriteFile(seed, []byte("insert into users (name) values ('bob');"), 0o644)
	h3, _, _ := templateHash(config{Migrations: migrations, Seed: seed})
	if h3 == h1 {
		t.Error("changing the seed did not change the hash")
	}

	os.WriteFile(filepath.Join(migrations, "003_more.sql"), []byte("select 1;"), 0o644)
	if h4, _, _ := templateHash(config{Migrations: migrations, Seed: seed}); h4 == h3 {
		t.Error("adding a migration did not change the hash")
	}
}

// Integration: built once, reused the second time, rebuilt after a migration changes.
func TestEnsureTemplateReuseAndRebuild(t *testing.T) {
	server := testServer(t)
	ctx := context.Background()
	migrations, seed := writeProject(t)
	const project = "tpltest" // its own name, so cleanup can't touch anything else

	name1, built, err := ensureTemplate(ctx, config{Server: server, Project: project, Migrations: migrations, Seed: seed})
	if err != nil || !built {
		t.Fatalf("first build: built=%v err=%v", built, err)
	}
	t.Cleanup(func() { dropTemplate(ctx, server, name1) })

	name2, built, _ := ensureTemplate(ctx, config{Server: server, Project: project, Migrations: migrations, Seed: seed})
	if built || name2 != name1 {
		t.Errorf("second call rebuilt (built=%v, %s vs %s)", built, name2, name1)
	}

	os.WriteFile(filepath.Join(migrations, "002_add_email.sql"),
		[]byte("alter table users add column email text, add column age int;"), 0o644)
	name3, built, err := ensureTemplate(ctx, config{Server: server, Project: project, Migrations: migrations, Seed: seed})
	if err != nil || !built || name3 == name1 {
		t.Errorf("edit did not trigger rebuild: built=%v err=%v", built, err)
	}
	t.Cleanup(func() { dropTemplate(ctx, server, name3) })
}

// TestBrokenMigration: exit 125, the message names the file and line,
// and no half-built database is left behind.
func TestBrokenMigration(t *testing.T) {
	server := testServer(t)
	ctx := context.Background()
	_, _, err := ensureTemplate(ctx, config{Server: server, Project: "brokentest", Migrations: "testdata/broken/migrations"})
	if err == nil || !strings.Contains(err.Error(), "002_bad.sql (line 2)") {
		t.Fatalf("error = %v, want it to mention 002_bad.sql (line 2)", err)
	}

	if got := runCmd([]string{"--server", server, "--migrations", "testdata/broken/migrations", "--", "true"}); got != exitOwnError {
		t.Errorf("exit code = %d, want %d", got, exitOwnError)
	}
	assertNoCopiesLeft(t, server) // also counts _build_ databases, since they aren't templates
}

// TestConcurrentBuildsOnce starts 5 builds of the same template at the same moment.
// Exactly one should build it; the others wait for the lock, then reuse it.
func TestConcurrentBuildsOnce(t *testing.T) {
	server := testServer(t)
	ctx := context.Background()
	migrations, seed := writeProject(t)

	var wg sync.WaitGroup
	var mu sync.Mutex // protects the shared counters below
	builds, names := 0, map[string]bool{}
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name, built, err := ensureTemplate(ctx, config{Server: server, Project: "concurrenttest", Migrations: migrations, Seed: seed})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Errorf("ensureTemplate: %v", err)
			}
			if built {
				builds++
			}
			names[name] = true
		}()
	}
	wg.Wait()

	if builds != 1 || len(names) != 1 {
		t.Errorf("builds = %d (want 1), distinct names = %d (want 1)", builds, len(names))
	}
	for name := range names {
		t.Cleanup(func() { dropTemplate(ctx, server, name) })
	}
}

// TestPruneKeepsNewest builds 4 templates for one project (a different seed each time)
// and checks only the 3 newest remain, with the oldest removed.
func TestPruneKeepsNewest(t *testing.T) {
	server := testServer(t)
	ctx := context.Background()
	migrations, seed := writeProject(t)

	var names []string
	for i := range 4 {
		os.WriteFile(seed, []byte(fmt.Sprintf("insert into users (name) values ('user%d');", i)), 0o644)
		name, _, err := ensureTemplate(ctx, config{Server: server, Project: "prunetest", Migrations: migrations, Seed: seed})
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
		time.Sleep(5 * time.Millisecond) // make sure each "built at" time is different
	}
	t.Cleanup(func() {
		for _, n := range names {
			dropTemplate(ctx, server, n)
		}
	})

	if exists, _ := databaseExists(ctx, server, names[0]); exists {
		t.Error("oldest template was not removed")
	}
	for _, n := range names[1:] {
		if exists, _ := databaseExists(ctx, server, n); !exists {
			t.Errorf("newer template %s was removed", n)
		}
	}
}

// Unit test: watched files and the command text are part of the fingerprint.
func TestTemplateHashWatch(t *testing.T) {
	inTempDir(t, "")
	os.MkdirAll("versions", 0o755)
	os.WriteFile("versions/001_init.py", []byte("v1"), 0o644)
	cfg := config{MigrateCmd: "alembic upgrade head", Watch: []string{"versions/*.py"}}

	h1, _, err := templateHash(cfg)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile("versions/001_init.py", []byte("v2"), 0o644)
	h2, _, _ := templateHash(cfg)
	if h2 == h1 {
		t.Error("changing a watched file did not change the hash")
	}
	cfg.MigrateCmd = "alembic upgrade heads"
	if h3, _, _ := templateHash(cfg); h3 == h2 {
		t.Error("changing migrate_cmd did not change the hash")
	}
	cfg.Watch = []string{"nothing/*.py"}
	if _, _, err := templateHash(cfg); err == nil || !strings.Contains(err.Error(), "matched no files") {
		t.Errorf("err = %v, want 'matched no files'", err)
	}
}

// Integration: this test binary stands in for a migration tool (like alembic). As
// migrate_cmd, it creates the users table; then the seed runs; then the child checks
// the seeded row. HELPER_MIGRATE is set inside the command string so only the
// migrate step sees it, not the child.
func TestMigrateCmd(t *testing.T) {
	server := testServer(t)
	_, seed := writeProject(t)
	migrate := fmt.Sprintf(`HELPER_MODE=1 HELPER_MIGRATE='create table users (id serial primary key, name text not null, email text)' %q -test.run='^TestHelperProcess$'`, os.Args[0])

	t.Setenv("HELPER_MODE", "1")
	t.Setenv("HELPER_CHECK_SEED", "1")
	t.Setenv("HELPER_EXIT", "0")
	got := runCmd([]string{"--server", server, "--project", "migratecmdtest",
		"--migrate-cmd", migrate, "--seed", seed, "--", os.Args[0], "-test.run=^TestHelperProcess$"})
	if got != 0 {
		t.Errorf("exit code = %d, want 0", got)
	}
	hash, _, _ := templateHash(config{MigrateCmd: migrate, Seed: seed})
	t.Cleanup(func() { dropTemplate(context.Background(), server, "freshtestdb_migratecmdtest_tpl_"+hash) })
}

// A failing migration tool: clear error, nothing left behind.
func TestMigrateCmdFailure(t *testing.T) {
	server := testServer(t)
	_, _, err := ensureTemplate(context.Background(),
		config{Server: server, Project: "migratefailtest", MigrateCmd: "exit 3", Env: "DATABASE_URL"})
	if err == nil || !strings.Contains(err.Error(), "migrate_cmd failed: exit status 3") {
		t.Errorf("err = %v", err)
	}
	assertNoCopiesLeft(t, server)
}
