package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// templateHash fingerprints everything that goes into the template: each migration
// file (name and contents, in order), the migrate_cmd text, every watched file, then the
// seed. Any change gives a different hash, and so a new template.
// It returns the first 12 hex characters plus the migration files in apply order.
func templateHash(cfg config) (string, []string, error) {
	var files []string
	if cfg.Migrations != "" {
		var err error
		// Glob returns matches sorted by name, so 001_… is applied before 002_….
		files, err = filepath.Glob(filepath.Join(cfg.Migrations, "*.sql"))
		if err != nil {
			return "", nil, err
		}
		if len(files) == 0 {
			return "", nil, fmt.Errorf("no *.sql files in %s", cfg.Migrations)
		}
	}

	h := sha256.New()
	add := func(label, name, path string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// The label, name and length go in before the contents, so two different sets of
		// files can never produce the same bytes (and the same hash) by accident.
		fmt.Fprintf(h, "%s:%s:%d\x00", label, name, len(data))
		h.Write(data)
		return nil
	}
	for _, f := range files {
		if err := add("migration", filepath.Base(f), f); err != nil {
			return "", nil, err
		}
	}

	// The command text itself: changing it (e.g. adding a flag) means a different template.
	if cfg.MigrateCmd != "" {
		fmt.Fprintf(h, "migrate_cmd:%s\x00", cfg.MigrateCmd)
	}

	// Files the migration tool reads. freshtestdb_pg can't see inside the tool, so these
	// tell it when the tool's migrations changed. The path is hashed as written (e.g.
	// "alembic/versions/001_init.py"), so two files with the same name in different
	// folders can't be confused.
	for _, pattern := range cfg.Watch {
		matches, err := filepath.Glob(pattern) // sorted, so the hash is stable
		if err != nil {
			return "", nil, fmt.Errorf("watch %q: %w", pattern, err)
		}
		if len(matches) == 0 {
			return "", nil, fmt.Errorf("watch %q matched no files (typo?)", pattern)
		}
		for _, m := range matches {
			if err := add("watch", m, m); err != nil {
				return "", nil, err
			}
		}
	}

	if cfg.Seed != "" {
		if err := add("seed", filepath.Base(cfg.Seed), cfg.Seed); err != nil {
			return "", nil, err
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:12], files, nil
}

// ensureTemplate returns the name of a ready template for the current settings,
// building it first if it doesn't exist. built reports whether it was built now.
func ensureTemplate(ctx context.Context, cfg config) (name string, built bool, err error) {
	server, project := cfg.Server, cfg.Project
	hash, files, err := templateHash(cfg)
	if err != nil {
		return "", false, fmt.Errorf("read migrations: %w", err)
	}
	name = "freshtestdb_" + project + "_tpl_" + hash

	// Fast path: no lock needed to see that the template is already there.
	exists, err := databaseExists(ctx, server, name)
	if err != nil || exists {
		return name, false, err
	}

	// Slow path: take a lock named after this template, so two runs that start at the
	// same moment don't both build it. The second one waits, then finds it already built.
	unlock, err := lockTemplate(ctx, server, name)
	if err != nil {
		return "", false, err
	}
	defer unlock()
	// Check again now that we hold the lock: whoever held it before may have built it.
	if exists, err = databaseExists(ctx, server, name); err != nil || exists {
		return name, false, err
	}

	source := fmt.Sprintf("%d migration files", len(files))
	if cfg.MigrateCmd != "" {
		source = "migrate_cmd"
	}
	fmt.Fprintf(os.Stderr, "freshtestdb_pg: building template %s (%s)\n", name, source)
	build := "freshtestdb_" + project + "_build_" + randHex()
	if err := createDatabase(ctx, server, build); err != nil {
		return "", false, err
	}
	markCreated(ctx, server, build, "build") // best effort: only affects what clean can remove safely
	// Until the template is complete, any failure drops what was half-built: the build
	// database, or the renamed one if marking it as a template fails. Uses the cleanup
	// timer, so it still happens if the build was interrupted by Ctrl-C.
	pending := build
	defer func() {
		if pending != "" {
			cctx, cancel := cleanupContext()
			defer cancel()
			if err := dropDatabase(cctx, server, pending); err != nil {
				// Say so instead of failing silently; `freshtestdb_pg clean` can remove it later.
				fmt.Fprintln(os.Stderr, "freshtestdb_pg: could not remove half-built database:", err)
			}
		}
	}()

	if cfg.MigrateCmd != "" {
		if err := runMigrateCmd(ctx, cfg, build); err != nil {
			return "", false, err
		}
	}
	if err := applyFiles(ctx, server, build, files, cfg.Seed); err != nil { // files is empty with migrate_cmd
		return "", false, err
	}

	// Rename only once it's fully built, so a half-built template can never be copied.
	q := func(s string) string { return pgx.Identifier{s}.Sanitize() }
	if err := execOnServer(ctx, server, "ALTER DATABASE "+q(build)+" RENAME TO "+q(name)); err != nil {
		return "", false, err
	}
	pending = name
	// Mark it as a template and block connections: Postgres refuses to copy a
	// database while anyone is connected to it.
	if err := execOnServer(ctx, server, "ALTER DATABASE "+q(name)+" WITH IS_TEMPLATE true ALLOW_CONNECTIONS false"); err != nil {
		return "", false, err
	}
	pending = "" // complete: nothing to clean up

	// Record when it was built, so pruning knows which templates are newest.
	// The value is our own number, never user input, so building the SQL string is safe here.
	execOnServer(ctx, server, fmt.Sprintf("COMMENT ON DATABASE %s IS 'freshtestdb built %d'",
		q(name), time.Now().UnixMilli()))

	pruneTemplates(ctx, server, project)
	return name, true, nil
}

// keepTemplates is how many templates per project are kept. More than one, so
// switching between git branches with different migrations doesn't rebuild every time.
const keepTemplates = 3

// lockTemplate takes a Postgres advisory lock keyed on the template name and returns
// a function that releases it. The lock lives on its own connection: if this process
// dies (even kill -9), the connection drops and Postgres releases the lock automatically.
func lockTemplate(ctx context.Context, server, name string) (unlock func(), err error) {
	conn, err := pgx.Connect(ctx, server)
	if err != nil {
		return nil, fmt.Errorf("connect to server: %w", err)
	}
	unlock = func() { conn.Close(context.Background()) } // closing the connection releases the lock

	// Advisory locks are keyed by a 64-bit number. hashtextextended turns the name into one.
	var got bool
	if err := conn.QueryRow(ctx, "select pg_try_advisory_lock(hashtextextended($1, 0))", name).Scan(&got); err != nil {
		unlock()
		return nil, err
	}
	if !got {
		// Someone else holds it: say so, then wait. Ctrl-C cancels ctx, which cancels the wait.
		fmt.Fprintf(os.Stderr, "freshtestdb_pg: another run is building %s, waiting\n", name)
		if _, err := conn.Exec(ctx, "select pg_advisory_lock(hashtextextended($1, 0))", name); err != nil {
			unlock()
			return nil, err
		}
	}
	return unlock, nil
}

// pruneTemplates drops this project's oldest templates, keeping the newest keepTemplates.
// Failures are only reported: a leftover template wastes disk space but breaks nothing.
func pruneTemplates(ctx context.Context, server, project string) {
	dbs, err := listDatabases(ctx, server, project)
	if err != nil {
		return
	}
	type tpl struct {
		name    string
		builtMs int64 // 0 if there's no "built at" note (built by an older version): treated as oldest
	}
	var all []tpl
	for _, d := range dbs {
		if !d.isTemplate {
			continue // copies and half-built databases are clean's job, not pruning's
		}
		t := tpl{name: d.name}
		fmt.Sscanf(d.comment, "freshtestdb built %d", &t.builtMs)
		all = append(all, t)
	}

	// Newest first, then drop everything after the first keepTemplates.
	slices.SortFunc(all, func(a, b tpl) int { return cmp.Compare(b.builtMs, a.builtMs) })
	for _, t := range all[min(keepTemplates, len(all)):] {
		if err := dropTemplate(ctx, server, t.name); err != nil {
			fmt.Fprintln(os.Stderr, "freshtestdb_pg: could not remove old template:", err)
		} else {
			fmt.Fprintln(os.Stderr, "freshtestdb_pg: removed old template", t.name)
		}
	}
}

// applyFiles runs each migration, then the seed, against the build database.
// Each file runs in its own transaction: either all of it applies, or none of it.
func applyFiles(ctx context.Context, server, db string, files []string, seedPath string) error {
	dbURL, err := withDatabase(server, db)
	if err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		return fmt.Errorf("connect to build database: %w", err)
	}
	// Closed before the rename, because Postgres can't rename a database that has connections.
	defer conn.Close(ctx)

	all := files
	if seedPath != "" {
		all = append(slices.Clone(files), seedPath)
	}
	for _, f := range all {
		sql, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		// Exec with no arguments uses Postgres's simple protocol, so a file can hold many statements.
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, string(sql))
			return err
		})
		if err != nil {
			return fmt.Errorf("apply %s%s: %w", filepath.Base(f), lineOf(sql, err), err) // names the failing file and line
		}
	}
	return nil
}

// lineOf turns Postgres's error position (a character offset into the file we
// sent) into " (line N)", so developers can jump straight to the problem.
func lineOf(sql []byte, err error) string {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Position == 0 {
		return "" // not every error has a position, e.g. a missing table referenced later
	}
	runes := []rune(string(sql)) // Position counts characters, not bytes (matters for non-ASCII)
	pos := min(int(pgErr.Position), len(runes))
	return fmt.Sprintf(" (line %d)", 1+strings.Count(string(runes[:pos-1]), "\n"))
}

// databaseExists reports whether a database with this exact name exists on the server.
func databaseExists(ctx context.Context, server, name string) (bool, error) {
	conn, err := pgx.Connect(ctx, server)
	if err != nil {
		return false, fmt.Errorf("connect to server: %w", err)
	}
	defer conn.Close(ctx)
	var exists bool
	// $1 is a query parameter: pgx sends the name separately, so it can never be injected as SQL.
	err = conn.QueryRow(ctx, "select exists(select 1 from pg_database where datname = $1)", name).Scan(&exists)
	return exists, err
}

// dropTemplate removes a template. Postgres refuses to drop a database marked as
// a template, so the flag is cleared first. Used when pruning old templates and by clean --templates.
func dropTemplate(ctx context.Context, server, name string) error {
	q := pgx.Identifier{name}.Sanitize()
	if err := execOnServer(ctx, server, "ALTER DATABASE "+q+" WITH IS_TEMPLATE false"); err != nil {
		return err
	}
	return dropDatabase(ctx, server, name)
}

// runMigrateCmd runs the user's migration tool against the build database, through the
// shell so pipes, && and quoting work as expected. Its output goes to stderr, so the
// test command's stdout stays clean. The command text is never printed: it may contain a password.
func runMigrateCmd(ctx context.Context, cfg config, db string) error {
	dbURL, err := withDatabase(cfg.Server, db)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "freshtestdb_pg: running migrate_cmd")

	// CommandContext stops the tool if the run is interrupted (Ctrl-C cancels ctx).
	cmd := exec.CommandContext(ctx, "sh", "-c", cfg.MigrateCmd)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.Env = append(os.Environ(), cfg.Env+"="+dbURL, "FRESHTESTDB_DATABASE="+db)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("migrate_cmd failed: %w", err) // e.g. "migrate_cmd failed: exit status 3"
	}
	return nil
}
