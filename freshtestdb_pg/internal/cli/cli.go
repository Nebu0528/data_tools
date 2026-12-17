// Package cli implements freshtestdb_pg's commands (run, clean, version), its
// exit codes and its signal handling. main.go only hands the arguments over.
package cli

import (
	"fmt"
	"os"
	"runtime/debug"
)

// exitOwnError is returned when freshtestdb_pg itself fails, as opposed to the
// user's command failing. 125 matches the convention used by `docker run` and `env`.
const exitOwnError = 125

const usage = `usage:
  freshtestdb_pg run [flags] -- <command> [args...]   run a command with a fresh database
  freshtestdb_pg clean [flags]                        remove leftover databases
  freshtestdb_pg version                              print the version
Run "freshtestdb_pg <command> -h" for flags.`

// Main runs the command line (without the program name) and returns the exit code.
// version is the release version stamped into main at build time, or "dev".
func Main(version string, args []string) int {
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
		fmt.Println("freshtestdb_pg", versionString(version))
		return 0
	case "-h", "--help", "help":
		fmt.Println(usage)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "freshtestdb_pg: unknown command %q\n%s\n", args[0], usage)
		return exitOwnError
	}
}

// versionString prefers the stamped version; when there is none ("dev") but the binary
// was installed with `go install …@v0.1.2`, Go records that module version, so use it.
func versionString(version string) string {
	if bi, ok := debug.ReadBuildInfo(); ok && version == "dev" && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}
