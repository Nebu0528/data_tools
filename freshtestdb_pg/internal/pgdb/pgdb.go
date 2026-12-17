// Package pgdb holds the small Postgres helpers freshtestdb_pg is built on:
// creating, copying, listing and dropping databases on a server, and the
// "who made this database" notes that clean relies on.
package pgdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"
)

// ExecOnServer opens a short-lived connection, runs one statement and closes it.
// CREATE and DROP DATABASE can't run inside a transaction, so a plain connection is used.
func ExecOnServer(ctx context.Context, server, sql string) error {
	conn, err := pgx.Connect(ctx, server)
	if err != nil {
		return fmt.Errorf("connect to server: %w", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, sql); err != nil {
		return fmt.Errorf("%s: %w", sql, err)
	}
	return nil
}

// CreateDatabase connects to the server's maintenance database and creates an empty one.
func CreateDatabase(ctx context.Context, server, name string) error {
	return ExecOnServer(ctx, server, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize())
}

// CopyDatabase clones the template into a new database. Postgres copies the files
// directly instead of re-running any SQL, which is where the speed comes from.
func CopyDatabase(ctx context.Context, server, template, name string) error {
	return ExecOnServer(ctx, server, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()+
		" TEMPLATE "+pgx.Identifier{template}.Sanitize())
}

// DropDatabase removes the copy. WITH (FORCE) (Postgres 13+) disconnects anything
// still connected, e.g. a test that crashed without closing its connection.
func DropDatabase(ctx context.Context, server, name string) error {
	return ExecOnServer(ctx, server, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
}

// WithDatabase returns the server URL with its database name swapped,
// e.g. postgres://u:p@host:5432/postgres → postgres://u:p@host:5432/freshtestdb_app_1a2b3c4d.
func WithDatabase(server, name string) (string, error) {
	u, err := url.Parse(server)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return "", fmt.Errorf("server must be a postgres:// URL")
	}
	u.Path = "/" + name
	return u.String(), nil
}

// RandHex returns 8 random hex characters. Shared by copy and build names.
func RandHex() string {
	b := make([]byte, 4)
	rand.Read(b) // never fails in Go 1.24+
	return hex.EncodeToString(b)
}

// CleanupContext is used for dropping databases. It ignores Ctrl-C (the run may
// already have been interrupted) but gives up after 30 seconds if the server is unreachable.
func CleanupContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 30*time.Second)
}

// DatabaseExists reports whether a database with this exact name exists on the server.
func DatabaseExists(ctx context.Context, server, name string) (bool, error) {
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

// DropTemplate removes a template. Postgres refuses to drop a database marked as
// a template, so the flag is cleared first. Used when pruning old templates and by clean --templates.
func DropTemplate(ctx context.Context, server, name string) error {
	q := pgx.Identifier{name}.Sanitize()
	if err := ExecOnServer(ctx, server, "ALTER DATABASE "+q+" WITH IS_TEMPLATE false"); err != nil {
		return err
	}
	return DropDatabase(ctx, server, name)
}

// DBInfo is one of this project's databases, as listed by ListDatabases.
type DBInfo struct {
	Name, Comment string
	IsTemplate    bool
}

// ListDatabases returns this project's databases (copies, half-built ones and templates)
// with their notes. Used by clean and by template pruning. It matches only the exact name
// shapes freshtestdb_pg creates, so another project's databases never match. The project
// name is already [a-z0-9_] (sanitizeProject), so it's safe inside the regular expression.
func ListDatabases(ctx context.Context, server, project string) ([]DBInfo, error) {
	conn, err := pgx.Connect(ctx, server)
	if err != nil {
		return nil, fmt.Errorf("connect to server: %w", err)
	}
	defer conn.Close(ctx)
	pattern := `^freshtestdb_` + project + `_(build_[0-9a-f]{8}|tpl_[0-9a-f]{12}|[0-9a-f]{8})$`
	rows, _ := conn.Query(ctx, `select datname, datistemplate, coalesce(shobj_description(oid, 'pg_database'), '')
		from pg_database where datname ~ $1 order by datname`, pattern)
	// CollectRows reads every row, closes them, and returns any error along the way.
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (DBInfo, error) {
		var d DBInfo
		err := row.Scan(&d.Name, &d.IsTemplate, &d.Comment) // scan first: Go doesn't fix the order of "return d, row.Scan(&d...)"
		return d, err
	})
}
