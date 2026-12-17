// Package config loads freshtestdb_pg's settings from four layers, each
// overriding the one before: built-in defaults, freshtestdb.yaml in the
// current folder, FRESHTESTDB_* environment variables, and flags.
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/pgdb"
	"go.yaml.in/yaml/v3"
)

// Config holds every setting for a run.
type Config struct {
	Server     string   `yaml:"server"`      // Postgres server URL, e.g. postgres://user:pass@localhost:5432/postgres
	Project    string   `yaml:"project"`     // used in database names; defaults to the current folder's name
	Migrations string   `yaml:"migrations"`  // folder of *.sql files
	Seed       string   `yaml:"seed"`        // SQL file applied after migrations
	Env        string   `yaml:"env"`         // variable name given to the command; default DATABASE_URL
	MigrateCmd string   `yaml:"migrate_cmd"` // e.g. "alembic upgrade head"; alternative to migrations
	Watch      []string `yaml:"watch"`       // glob patterns of files the migration tool reads
}

// Load builds the settings in four layers, each overriding the one before:
// built-in defaults → freshtestdb.yaml in the current folder → FRESHTESTDB_* env vars → flags.
// It returns the settings and the user's command (everything after "--").
// The caller passes the flag set, so `clean` can add its own flags (--older-than, --templates)
// and still share --server, --project, the yaml and env vars. forRun is false for clean:
// it skips the run-only checks (a command, migrate_cmd rules).
func Load(fset *flag.FlagSet, args []string, forRun bool) (Config, []string, error) {
	cfg := Config{Env: "DATABASE_URL"} // 1. defaults

	// One table drives both the env vars and the flags, so they can never drift apart.
	settings := []struct {
		name  string  // flag --<name>, env var FRESHTESTDB_<NAME>
		dst   *string // which config field it sets
		usage string
	}{
		{"server", &cfg.Server, "Postgres server URL (postgres://...)"},
		{"project", &cfg.Project, "name used in database names (default: current folder name)"},
		{"migrations", &cfg.Migrations, "folder of *.sql migration files, applied in name order"},
		{"seed", &cfg.Seed, "SQL file with seed data, applied after migrations"},
		{"env", &cfg.Env, "environment variable given to your command (default DATABASE_URL)"},
		// Flag --migrate-cmd, env var FRESHTESTDB_MIGRATE_CMD. (watch is a list, so it's YAML-only in v1.)
		{"migrate-cmd", &cfg.MigrateCmd, `command that applies your migrations, e.g. "alembic upgrade head"`},
	}

	// Parse the flags first, so `-h` works even when freshtestdb.yaml is broken.
	// They're applied last (step 4), so they still override everything else.
	// Their defaults are deliberately empty, not config values: `-h` prints
	// defaults, and that would print the server URL with its password.
	for _, s := range settings {
		fset.String(s.name, "", s.usage)
	}
	if err := fset.Parse(args); err != nil {
		return cfg, nil, err // includes flag.ErrHelp for -h, which runCmd treats as success
	}

	// 2. freshtestdb.yaml, if there is one. Unknown keys are an error, so a typo like
	//    "seeed:" is caught instead of silently ignored.
	if f, err := os.Open("freshtestdb.yaml"); err == nil {
		defer f.Close()
		dec := yaml.NewDecoder(f)
		dec.KnownFields(true)
		if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) { // an empty file is fine
			return cfg, nil, fmt.Errorf("freshtestdb.yaml: %w", err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return cfg, nil, err // exists but unreadable, e.g. permissions
	}

	// 3. Environment variables. Their names use underscores, so "migrate-cmd" becomes
	//    FRESHTESTDB_MIGRATE_CMD.
	for _, s := range settings {
		if v := os.Getenv("FRESHTESTDB_" + strings.ToUpper(strings.ReplaceAll(s.name, "-", "_"))); v != "" {
			*s.dst = v
		}
	}

	// 4. Flags. Visit only calls back for flags that were actually given on the command line.
	fset.Visit(func(f *flag.Flag) {
		for _, s := range settings {
			if s.name == f.Name {
				*s.dst = f.Value.String()
			}
		}
	})

	return cfg, fset.Args(), validate(&cfg, fset.Args(), forRun)
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// validate checks the merged settings and fills in the project name.
// Error messages never include the server URL, because it may contain a password.
func validate(cfg *Config, command []string, forRun bool) error {
	if cfg.Server == "" {
		return errors.New("no server: set server in freshtestdb.yaml, FRESHTESTDB_SERVER, or --server")
	}
	if _, err := pgdb.WithDatabase(cfg.Server, "check"); err != nil {
		return err // "server must be a postgres:// URL"
	}
	if !envName.MatchString(cfg.Env) {
		return fmt.Errorf("env %q is not a valid environment variable name", cfg.Env)
	}
	if forRun { // checks that only matter when building templates and running a command
		if cfg.Migrations != "" && cfg.MigrateCmd != "" {
			return errors.New("set either migrations (a folder of .sql files) or migrate_cmd (a migration tool), not both")
		}
		if cfg.MigrateCmd != "" && len(cfg.Watch) == 0 {
			fmt.Fprintln(os.Stderr, "freshtestdb_pg: warning: no watch patterns, so the template only rebuilds "+
				"when migrate_cmd itself changes. Add e.g. watch: [\"alembic/versions/*.py\"]")
		}
		if len(command) == 0 {
			return errors.New("no command: put the command to run after --, e.g. freshtestdb_pg run -- pytest")
		}
	}
	if cfg.Project == "" {
		dir, _ := os.Getwd()
		cfg.Project = filepath.Base(dir)
	}
	cfg.Project = SanitizeProject(cfg.Project)
	return nil
}

var unsafeChars = regexp.MustCompile(`[^a-z0-9_]+`)

// SanitizeProject turns any name into a safe identifier, e.g. "My-App.v2" → "my_app_v2".
// It's capped at 30 characters so the longest name we create
// ("freshtestdb_<project>_tpl_<12-char hash>") stays within Postgres's 63-character limit.
func SanitizeProject(name string) string {
	p := unsafeChars.ReplaceAllString(strings.ToLower(name), "_")
	if len(p) > 30 {
		p = p[:30]
	}
	if p == "" {
		p = "project"
	}
	return p
}
