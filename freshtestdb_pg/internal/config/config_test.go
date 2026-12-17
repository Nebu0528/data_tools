// Black-box tests: they use only config's public API (and testutil, which itself imports config).
package config_test

import (
	"errors"
	"flag"
	"strings"
	"testing"

	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/config"
	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/testutil"
)

// Each layer overrides the one before: file → env var → flag.
func TestConfigPrecedence(t *testing.T) {
	testutil.InTempDir(t, "server: postgres://file/db\nseed: file.sql\nenv: FILE_URL\n")
	t.Setenv("FRESHTESTDB_SEED", "env.sql") // overrides the file
	cfg, cmd, err := config.Load(flag.NewFlagSet("run", flag.ContinueOnError), []string{"--env", "FLAG_URL", "--", "pytest", "-x"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "postgres://file/db" || cfg.Seed != "env.sql" || cfg.Env != "FLAG_URL" {
		t.Errorf("got %+v", cfg)
	}
	if strings.Join(cmd, " ") != "pytest -x" {
		t.Errorf("command = %v", cmd)
	}
}

// A typo in the config file is reported, not silently ignored.
func TestConfigUnknownKey(t *testing.T) {
	testutil.InTempDir(t, "server: postgres://h/db\nseeed: seed.sql\n")
	if _, _, err := config.Load(flag.NewFlagSet("run", flag.ContinueOnError), []string{"--", "true"}, true); err == nil || !strings.Contains(err.Error(), "seeed") {
		t.Errorf("err = %v, want it to mention seeed", err)
	}
}

func TestConfigValidation(t *testing.T) {
	testutil.InTempDir(t, "")
	cases := map[string][]string{
		"no server":                       {"--", "true"},
		"not a URL":                       {"--server", "host=h dbname=x", "--", "true"},
		"bad env name":                    {"--server", "postgres://h/db", "--env", "1BAD", "--", "true"},
		"no command":                      {"--server", "postgres://h/db"},
		"both migrations and migrate-cmd": {"--server", "postgres://h/db", "--migrations", "m", "--migrate-cmd", "x", "--", "true"},
	}
	for name, args := range cases {
		if _, _, err := config.Load(flag.NewFlagSet("run", flag.ContinueOnError), args, true); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestSanitizeProject(t *testing.T) {
	for in, want := range map[string]string{
		"My-App.v2":             "my_app_v2",
		"":                      "project",
		strings.Repeat("a", 40): strings.Repeat("a", 30),
	} {
		if got := config.SanitizeProject(in); got != want {
			t.Errorf("config.SanitizeProject(%q) = %q, want %q", in, got, want)
		}
	}
}

// -h must work even when freshtestdb.yaml is broken, so users can always get help.
func TestHelpWithBrokenConfig(t *testing.T) {
	testutil.InTempDir(t, "seeed: typo\n")
	if _, _, err := config.Load(flag.NewFlagSet("run", flag.ContinueOnError), []string{"-h"}, true); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("err = %v, want flag.ErrHelp", err)
	}
}
