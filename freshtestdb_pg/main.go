// Command freshtestdb_pg gives every test run its own fresh Postgres database, copied
// from a template that already has your migrations and seed data applied.
// The code lives in internal/; this file only starts it.
package main

import (
	"os"

	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/cli"
)

// version is set at release time with -ldflags "-X main.version=v0.1.2".
var version = "dev"

func main() {
	// os.Exit skips deferred functions, so all real work happens in cli.Main,
	// whose defers run normally before we exit with its result.
	os.Exit(cli.Main(version, os.Args[1:]))
}
