package main

import (
	"errors"
	"flag"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// inTempDir runs the test in an empty folder, optionally with a freshtestdb.yaml.
func inTempDir(t *testing.T, yamlText string) {
	t.Helper()
	t.Chdir(t.TempDir())
	if yamlText != "" {
		if err := os.WriteFile("freshtestdb.yaml", []byte(yamlText), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Each layer overrides the one before: file → env var → flag.
func TestConfigPrecedence(t *testing.T) {
	inTempDir(t, "server: postgres://file/db\nseed: file.sql\nenv: FILE_URL\n")
	t.Setenv("FRESHTESTDB_SEED", "env.sql") // overrides the file
	cfg, cmd, err := loadConfig(flag.NewFlagSet("run", flag.ContinueOnError), []string{"--env", "FLAG_URL", "--", "pytest", "-x"}, true)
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
	inTempDir(t, "server: postgres://h/db\nseeed: seed.sql\n")
	if _, _, err := loadConfig(flag.NewFlagSet("run", flag.ContinueOnError), []string{"--", "true"}, true); err == nil || !strings.Contains(err.Error(), "seeed") {
		t.Errorf("err = %v, want it to mention seeed", err)
	}
}

func TestConfigValidation(t *testing.T) {
	inTempDir(t, "")
	cases := map[string][]string{
		"no server":                       {"--", "true"},
		"not a URL":                       {"--server", "host=h dbname=x", "--", "true"},
		"bad env name":                    {"--server", "postgres://h/db", "--env", "1BAD", "--", "true"},
		"no command":                      {"--server", "postgres://h/db"},
		"both migrations and migrate-cmd": {"--server", "postgres://h/db", "--migrations", "m", "--migrate-cmd", "x", "--", "true"},
	}
	for name, args := range cases {
		if _, _, err := loadConfig(flag.NewFlagSet("run", flag.ContinueOnError), args, true); err == nil {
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
		if got := sanitizeProject(in); got != want {
			t.Errorf("sanitizeProject(%q) = %q, want %q", in, got, want)
		}
	}
}

// -h must work even when freshtestdb.yaml is broken, so users can always get help.
func TestHelpWithBrokenConfig(t *testing.T) {
	inTempDir(t, "seeed: typo\n")
	if _, _, err := loadConfig(flag.NewFlagSet("run", flag.ContinueOnError), []string{"-h"}, true); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("err = %v, want flag.ErrHelp", err)
	}
}

// The password must never appear in anything we print: not in errors, not in -h.
// This runs the real binary and checks everything it outputs. No database needed.
func TestNoPasswordInOutput(t *testing.T) {
	bin := buildBinary(t)
	// Port 1 refuses connections, so this fails fast at "connect to server".
	out, _ := exec.Command(bin, "run", "--server", "postgres://u:s3cret@127.0.0.1:1/db", "--", "true").CombinedOutput()
	help := exec.Command(bin, "run", "-h")
	help.Env = append(os.Environ(), "FRESHTESTDB_SERVER=postgres://u:s3cret@127.0.0.1:1/db")
	helpOut, _ := help.CombinedOutput()

	for what, text := range map[string][]byte{"error output": out, "help output": helpOut} {
		if strings.Contains(string(text), "s3cret") {
			t.Errorf("%s contains the password:\n%s", what, text)
		}
	}
}
