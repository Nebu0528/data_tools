package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
)

// cleanCmd implements `freshtestdb_pg clean [--older-than DURATION] [--templates]`.
// It removes this project's leftover copies and half-built databases, never ones a running
// test may be using, and lists everything it removes.
func cleanCmd(args []string) int {
	fset := flag.NewFlagSet("clean", flag.ContinueOnError)
	olderThan := fset.Duration("older-than", 0, "also remove copies older than this (e.g. 1h), even if they may be in use")
	templates := fset.Bool("templates", false, "also remove this project's templates (the next run rebuilds)")
	cfg, _, err := loadConfig(fset, args, false) // same server/project settings as run; no command needed
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "freshtestdb_pg:", err)
		return exitOwnError
	}

	ctx, cancel := cleanupContext()
	defer cancel()
	dbs, err := listDatabases(ctx, cfg.Server, cfg.Project)
	if err != nil {
		fmt.Fprintln(os.Stderr, "freshtestdb_pg: list databases:", err)
		return exitOwnError
	}

	removed, skipped := 0, 0
	for _, d := range dbs {
		var err error
		switch {
		case d.isTemplate && *templates:
			err = dropTemplate(ctx, cfg.Server, d.name)
		case d.isTemplate:
			continue // templates are only removed with --templates
		case canRemove(d.comment, *olderThan):
			err = dropDatabase(ctx, cfg.Server, d.name)
		default:
			skipped++
			continue
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "freshtestdb_pg: could not remove", d.name+":", err)
			continue
		}
		fmt.Println("removed", d.name) // stdout: this list is clean's actual output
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
	c, ok := parseCreator(comment)
	if !ok {
		return olderThan > 0 // unknown owner and age: only when the user explicitly asked
	}
	if c.processGone() {
		return true // made on this machine by a process that no longer exists: a leftover
	}
	return olderThan > 0 && time.Since(c.created) > olderThan
}

// dbInfo is one of this project's databases, as listed by listDatabases.
type dbInfo struct {
	name, comment string
	isTemplate    bool
}

// listDatabases returns this project's databases (copies, half-built ones and templates)
// with their notes. Used by clean and by template pruning. It matches only the exact name
// shapes freshtestdb_pg creates, so another project's databases never match. The project
// name is already [a-z0-9_] (sanitizeProject), so it's safe inside the regular expression.
func listDatabases(ctx context.Context, server, project string) ([]dbInfo, error) {
	conn, err := pgx.Connect(ctx, server)
	if err != nil {
		return nil, fmt.Errorf("connect to server: %w", err)
	}
	defer conn.Close(ctx)
	pattern := `^freshtestdb_` + project + `_(build_[0-9a-f]{8}|tpl_[0-9a-f]{12}|[0-9a-f]{8})$`
	rows, _ := conn.Query(ctx, `select datname, datistemplate, coalesce(shobj_description(oid, 'pg_database'), '')
		from pg_database where datname ~ $1 order by datname`, pattern)
	// CollectRows reads every row, closes them, and returns any error along the way.
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (dbInfo, error) {
		var d dbInfo
		err := row.Scan(&d.name, &d.isTemplate, &d.comment) // scan first: Go doesn't fix the order of "return d, row.Scan(&d...)"
		return d, err
	})
}
