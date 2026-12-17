package template

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/config"
	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/pgdb"
	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/testutil"
)

// writeBenchProject generates a realistic-ish project in a temp folder:
// 50 migrations (tables, foreign keys, indexes, an ALTER every 5th file) and a
// seed of 10,000 rows written as plain INSERT statements, like a hand-maintained seed file.
func writeBenchProject(b *testing.B) (migrations, seed string) {
	b.Helper()
	dir := b.TempDir()
	migrations = filepath.Join(dir, "migrations")
	if err := os.Mkdir(migrations, 0o755); err != nil {
		b.Fatal(err)
	}
	for i := 1; i <= 50; i++ {
		var sql strings.Builder
		fmt.Fprintf(&sql, "create table t%02d (id bigserial primary key, name text not null, created_at timestamptz not null default now()", i)
		if i > 1 {
			fmt.Fprintf(&sql, ", parent_id bigint references t%02d(id)", i-1) // foreign key to the previous table
		}
		sql.WriteString(");\n")
		fmt.Fprintf(&sql, "create index on t%02d (name);\n", i)
		if i%5 == 0 {
			fmt.Fprintf(&sql, "alter table t%02d add column note text;\n", i-1) // schemas change over time
		}
		os.WriteFile(filepath.Join(migrations, fmt.Sprintf("%03d_t%02d.sql", i, i)), []byte(sql.String()), 0o644)
	}

	// Seed size: 10,000 rows by default; FRESHTESTDB_BENCH_ROWS=100000 tries a bigger seed.
	// Written as INSERT statements of 1,000 rows each.
	rows, err := strconv.Atoi(os.Getenv("FRESHTESTDB_BENCH_ROWS"))
	if err != nil || rows < 1000 {
		rows = 10000
	}
	var s strings.Builder
	for batch := 0; batch < rows/1000; batch++ {
		s.WriteString("insert into t01 (name) values ")
		for j := 0; j < 1000; j++ {
			if j > 0 {
				s.WriteString(",")
			}
			fmt.Fprintf(&s, "('user_%d')", batch*1000+j)
		}
		s.WriteString(";\n")
	}
	seed = filepath.Join(dir, "seed.sql")
	os.WriteFile(seed, []byte(s.String()), 0o644)
	return migrations, seed
}

// BenchmarkFromScratch measures what tests do today: create an empty database,
// run every migration and the seed, then drop it.
func BenchmarkFromScratch(b *testing.B) {
	server := testutil.TestServer(b)
	ctx := context.Background()
	migrations, seed := writeBenchProject(b)
	_, files, err := Hash(config.Config{Migrations: migrations, Seed: seed}) // reuse the same file listing and order
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() { // Go 1.24+: only the code inside the loop is timed
		name := "freshtestdb_bench_" + pgdb.RandHex()
		if err := pgdb.CreateDatabase(ctx, server, name); err != nil {
			b.Fatal(err)
		}
		if err := applyFiles(ctx, server, name, files, seed); err != nil {
			b.Fatal(err)
		}
		pgdb.DropDatabase(ctx, server, name)
	}
}

// BenchmarkCopyTemplate measures what freshtestdb_pg does on every run after the first:
// copy the ready template, then drop the copy, using the same copyDatabase the tool runs.
func BenchmarkCopyTemplate(b *testing.B) {
	server := testutil.TestServer(b)
	ctx := context.Background()
	migrations, seed := writeBenchProject(b)

	// Setup, not timed: build the template once, exactly like the first real run.
	tpl, _, err := Ensure(ctx, config.Config{Server: server, Project: "bench", Migrations: migrations, Seed: seed})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { pgdb.DropTemplate(ctx, server, tpl) })

	for b.Loop() {
		name := "freshtestdb_bench_" + pgdb.RandHex()
		if err := pgdb.CopyDatabase(ctx, server, tpl, name); err != nil {
			b.Fatal(err)
		}
		pgdb.DropDatabase(ctx, server, name)
	}
}
