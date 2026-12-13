// Package main is the freshtestdb_pg command-line tool.
// It gives every test run its own fresh Postgres database, copied from a
// template that already has your migrations and seed data applied.
package main

import (
	"fmt"
	"os"
	"runtime/debug"
)

// exitOwnError is returned when freshtestdb_pg itself fails, as opposed to the
// user's command failing. 125 matches the convention used by `docker run` and `env`.
const exitOwnError = 125

// version is set at release time with -ldflags "-X main.version=v0.1.0". When installed with
// `go install …@v0.1.0`, Go records the module version itself, which versionString reads.
var version = "dev"

func versionString() string {
	if bi, ok := debug.ReadBuildInfo(); ok && version == "dev" && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}

const usage = `usage:
  freshtestdb_pg run [flags] -- <command> [args...]   run a command with a fresh database
  freshtestdb_pg clean [flags]                        remove leftover databases
  freshtestdb_pg version                              print the version
Run "freshtestdb_pg <command> -h" for flags.`

func main() {
	// os.Exit skips deferred functions, so all real work happens in realMain,
	// whose defers run normally before we exit with its result.
	os.Exit(realMain(os.Args[1:]))
}

func realMain(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage)
		return exitOwnError
	}
	switch args[0] {
	case "run":
		return runCmd(args[1:])
	case "clean":
		return cleanCmd(args[1:])
	case "version":
		fmt.Println("freshtestdb_pg", versionString())
		return 0
	case "-h", "--help", "help":
		fmt.Println(usage)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "freshtestdb_pg: unknown command %q\n%s\n", args[0], usage)
		return exitOwnError
	}
}
