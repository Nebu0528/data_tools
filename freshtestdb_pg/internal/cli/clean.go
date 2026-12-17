package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/config"
	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/pgdb"
)

// cleanCmd implements `freshtestdb_pg clean [--older-than DURATION] [--templates]`.
// It removes this project's leftover copies and half-built databases, never ones a running
// test may be using, and lists everything it removes.
func cleanCmd(args []string) int {
	fset := flag.NewFlagSet("clean", flag.ContinueOnError)
	olderThan := fset.Duration("older-than", 0, "also remove copies older than this (e.g. 1h), even if they may be in use")
	templates := fset.Bool("templates", false, "also remove this project's templates (the next run rebuilds)")
	cfg, _, err := config.Load(fset, args, false) // same server/project settings as run; no command needed
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "freshtestdb_pg:", err)
		return exitOwnError
	}

	ctx, cancel := pgdb.CleanupContext()
	defer cancel()
	dbs, err := pgdb.ListDatabases(ctx, cfg.Server, cfg.Project)
	if err != nil {
		fmt.Fprintln(os.Stderr, "freshtestdb_pg: list databases:", err)
		return exitOwnError
	}

	removed, skipped := 0, 0
	for _, d := range dbs {
		var err error
		switch {
		case d.IsTemplate && *templates:
			err = pgdb.DropTemplate(ctx, cfg.Server, d.Name)
		case d.IsTemplate:
			continue // templates are only removed with --templates
		case canRemove(d.Comment, *olderThan):
			err = pgdb.DropDatabase(ctx, cfg.Server, d.Name)
		default:
			skipped++
			continue
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "freshtestdb_pg: could not remove", d.Name+":", err)
			continue
		}
		fmt.Println("removed", d.Name) // stdout: this list is clean's actual output
		removed++
	}

	fmt.Printf("removed %d database(s)\n", removed)
	if skipped > 0 {
		fmt.Printf("kept %d that may still be in use (running here, or from another machine); "+
			"use --older-than 1h to remove old ones\n", skipped)
	}
	return 0
}

// canRemove decides whether a copy or build database is safe to remove.
func canRemove(comment string, olderThan time.Duration) bool {
	c, ok := pgdb.ParseCreator(comment)
	if !ok {
		return olderThan > 0 // unknown owner and age: only when the user explicitly asked
	}
	if c.ProcessGone() {
		return true // made on this machine by a process that no longer exists: a leftover
	}
	return olderThan > 0 && time.Since(c.Created) > olderThan
}
