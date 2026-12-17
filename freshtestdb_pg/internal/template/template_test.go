package template

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/config"
	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/pgdb"
	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/testutil"
)

// Unit test, no database: the hash must be stable and must change when any input changes.
func TestTemplateHash(t *testing.T) {
	migrations, seed := testutil.WriteProject(t)
	h1, files, err := Hash(config.Config{Migrations: migrations, Seed: seed})
	if err != nil || len(files) != 2 {
		t.Fatalf("hash: %v, files: %v", err, files)
	}
	if h2, _, _ := Hash(config.Config{Migrations: migrations, Seed: seed}); h2 != h1 {
		t.Error("same inputs gave a different hash")
	}

	os.WriteFile(seed, []byte("insert into users (name) values ('bob');"), 0o644)
	h3, _, _ := Hash(config.Config{Migrations: migrations, Seed: seed})
	if h3 == h1 {
		t.Error("changing the seed did not change the hash")
	}

	os.WriteFile(filepath.Join(migrations, "003_more.sql"), []byte("select 1;"), 0o644)
	if h4, _, _ := Hash(config.Config{Migrations: migrations, Seed: seed}); h4 == h3 {
		t.Error("adding a migration did not change the hash")
	}
}

// Integration: built once, reused the second time, rebuilt after a migration changes.
func TestEnsureTemplateReuseAndRebuild(t *testing.T) {
	server := testutil.TestServer(t)
	ctx := context.Background()
	migrations, seed := testutil.WriteProject(t)
	const project = "tpltest" // its own name, so cleanup can't touch anything else

	name1, built, err := Ensure(ctx, config.Config{Server: server, Project: project, Migrations: migrations, Seed: seed})
	if err != nil || !built {
		t.Fatalf("first build: built=%v err=%v", built, err)
	}
	t.Cleanup(func() { pgdb.DropTemplate(ctx, server, name1) })

	name2, built, _ := Ensure(ctx, config.Config{Server: server, Project: project, Migrations: migrations, Seed: seed})
	if built || name2 != name1 {
		t.Errorf("second call rebuilt (built=%v, %s vs %s)", built, name2, name1)
	}

	os.WriteFile(filepath.Join(migrations, "002_add_email.sql"),
		[]byte("alter table users add column email text, add column age int;"), 0o644)
	name3, built, err := Ensure(ctx, config.Config{Server: server, Project: project, Migrations: migrations, Seed: seed})
	if err != nil || !built || name3 == name1 {
		t.Errorf("edit did not trigger rebuild: built=%v err=%v", built, err)
	}
	t.Cleanup(func() { pgdb.DropTemplate(ctx, server, name3) })
}

// TestBrokenMigration: the error names the file and line,
// and no half-built database is left behind.
func TestBrokenMigration(t *testing.T) {
	server := testutil.TestServer(t)
	ctx := context.Background()
	_, _, err := Ensure(ctx, config.Config{Server: server, Project: "brokentest", Migrations: testutil.Testdata("broken", "migrations")})
	if err == nil || !strings.Contains(err.Error(), "002_bad.sql (line 2)") {
		t.Fatalf("error = %v, want it to mention 002_bad.sql (line 2)", err)
	}

	testutil.AssertNoCopiesLeft(t, server, "brokentest") // no half-built database left behind
}

// TestConcurrentBuildsOnce starts 5 builds of the same template at the same moment.
// Exactly one should build it; the others wait for the lock, then reuse it.
func TestConcurrentBuildsOnce(t *testing.T) {
	server := testutil.TestServer(t)
	ctx := context.Background()
	migrations, seed := testutil.WriteProject(t)

	var wg sync.WaitGroup
	var mu sync.Mutex // protects the shared counters below
	builds, names := 0, map[string]bool{}
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name, built, err := Ensure(ctx, config.Config{Server: server, Project: "concurrenttest", Migrations: migrations, Seed: seed})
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
		t.Cleanup(func() { pgdb.DropTemplate(ctx, server, name) })
	}
}

// TestPruneKeepsNewest builds 4 templates for one project (a different seed each time)
// and checks only the 3 newest remain, with the oldest removed.
func TestPruneKeepsNewest(t *testing.T) {
	server := testutil.TestServer(t)
	ctx := context.Background()
	migrations, seed := testutil.WriteProject(t)

	var names []string
	for i := range 4 {
		os.WriteFile(seed, []byte(fmt.Sprintf("insert into users (name) values ('user%d');", i)), 0o644)
		name, _, err := Ensure(ctx, config.Config{Server: server, Project: "prunetest", Migrations: migrations, Seed: seed})
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
		time.Sleep(5 * time.Millisecond) // make sure each "built at" time is different
	}
	t.Cleanup(func() {
		for _, n := range names {
			pgdb.DropTemplate(ctx, server, n)
		}
	})

	if exists, _ := pgdb.DatabaseExists(ctx, server, names[0]); exists {
		t.Error("oldest template was not removed")
	}
	for _, n := range names[1:] {
		if exists, _ := pgdb.DatabaseExists(ctx, server, n); !exists {
			t.Errorf("newer template %s was removed", n)
		}
	}
}

// Unit test: watched files and the command text are part of the fingerprint.
func TestTemplateHashWatch(t *testing.T) {
	testutil.InTempDir(t, "")
	os.MkdirAll("versions", 0o755)
	os.WriteFile("versions/001_init.py", []byte("v1"), 0o644)
	cfg := config.Config{MigrateCmd: "alembic upgrade head", Watch: []string{"versions/*.py"}}

	h1, _, err := Hash(cfg)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile("versions/001_init.py", []byte("v2"), 0o644)
	h2, _, _ := Hash(cfg)
	if h2 == h1 {
		t.Error("changing a watched file did not change the hash")
	}
	cfg.MigrateCmd = "alembic upgrade heads"
	if h3, _, _ := Hash(cfg); h3 == h2 {
		t.Error("changing migrate_cmd did not change the hash")
	}
	cfg.Watch = []string{"nothing/*.py"}
	if _, _, err := Hash(cfg); err == nil || !strings.Contains(err.Error(), "matched no files") {
		t.Errorf("err = %v, want 'matched no files'", err)
	}
}

// A failing migration tool: clear error, nothing left behind.
func TestMigrateCmdFailure(t *testing.T) {
	server := testutil.TestServer(t)
	_, _, err := Ensure(context.Background(),
		config.Config{Server: server, Project: "migratefailtest", MigrateCmd: "exit 3", Env: "DATABASE_URL"})
	if err == nil || !strings.Contains(err.Error(), "migrate_cmd failed: exit status 3") {
		t.Errorf("err = %v", err)
	}
	testutil.AssertNoCopiesLeft(t, server, "migratefailtest")
}
