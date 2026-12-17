# Spec: freshtestdb_pg — V1

**Repo and module:** this tool lives in the folder `freshtestdb_pg/` of the `github.com/Nebu0528/data_tools` repository, with module path `github.com/Nebu0528/data_tools/freshtestdb_pg`. Install with `go install github.com/Nebu0528/data_tools/freshtestdb_pg@latest`. Release tags are prefixed with the folder, e.g. `freshtestdb_pg/v0.1.0`. The `_pg` suffix leaves room for other engines later, e.g. `freshtestdb_mysql`.

## Assumptions (correct any before planning)
1. **CLI only in v1.** No importable Go library API, no HTTP service, no proxy.
2. **Postgres 13 or newer** on the server. Needed for `DROP DATABASE … WITH (FORCE)`, which makes cleanup reliable.
3. The connecting user has the **`CREATEDB`** privilege. The default `postgres` superuser in Docker has it.
4. freshtestdb_pg talks to an **existing** Postgres server (local, in Docker or in CI). It never starts Postgres itself.
5. **Go 1.23**, the version installed on this machine. Dependencies must support it, or we upgrade Go first (see Open Questions).
6. Tests get their database through **`DATABASE_URL`**. The variable name can be configured.
7. Users are developers on macOS or Linux, locally and in CI. v1 doesn't build on Windows (`syscall.Kill` in created.go is Unix-only).

## Objective
Give every test run its own clean Postgres database, already migrated and seeded, in about a second, by putting `freshtestdb_pg run --` in front of the test command the developer already uses. No code changes, any language.

### User stories
- As a developer, I run `freshtestdb_pg run -- pytest` and my tests get a fresh database without waiting for migrations.
- As a developer, when I add a migration, the next `freshtestdb_pg run` notices and rebuilds the template automatically.
- As a developer, if my tests crash or I press Ctrl-C, the database copy is still removed.
- As a CI author, `freshtestdb_pg run -- go test ./...` exits with exactly the test command's exit code, so CI passes or fails correctly.
- As a developer running two terminals at once, both runs work without interfering with each other.

## How It Works
**Names.** `<p>` is the project name: the `project` setting, defaulting to the current directory's name, sanitized to `[a-z0-9_]`.
- Template: `freshtestdb_<p>_tpl_<hash12>`
- Copy: `freshtestdb_<p>_<rand8>`
- Build in progress: `freshtestdb_<p>_build_<rand8>`

**Template hash.** SHA-256 over:
- the content of every file in `migrations` (sorted by path),
- the `seed` file,
- the `migrate_cmd` string,
- the content of every file matched by `watch`.

Shorten it to 12 hex characters.

**`freshtestdb_pg run -- <cmd> [args…]`:**
1. Load config, compute the hash, and connect to `server`.
2. If the template doesn't exist:
   1. Take a Postgres advisory lock keyed on the hash, so concurrent runs build it only once.
   2. Re-check that the template still doesn't exist.
   3. Create a build database and apply migrations to it:
      - **SQL folder mode:** each `*.sql` file in lexical order, each in its own transaction.
      - **Command mode:** run `migrate_cmd` with the env var pointing at the build database.
   4. Apply `seed`.
   5. Rename the build database to the template name, then mark it `IS_TEMPLATE true` and `ALLOW_CONNECTIONS false`.
   6. Keep this project's 3 newest templates and drop older ones (decided in Task 5: switching git branches shouldn't force a rebuild every time). Each template gets a "built at" note in its database COMMENT for ordering.
   7. Release the lock.

   If any step fails, drop the build database and exit 125 with the failing file or command and the Postgres error.
3. `CREATE DATABASE <copy> TEMPLATE <template>`.
4. Run `<cmd>` with these environment variables set:
   - `DATABASE_URL` (or the configured `env` name) pointing at the copy
   - `FRESHTESTDB_DATABASE=<copy>`

   Forward SIGINT and SIGTERM to the child process.
5. When the child exits, for any reason, run `DROP DATABASE <copy> WITH (FORCE)`.
6. Exit with the child's exit code. If freshtestdb_pg itself failed, exit **125**.

**`freshtestdb_pg clean [--older-than DURATION] [--templates]`:**
- Each copy and build records who made it in its `COMMENT`: `freshtestdb copy <unix ms> <machine fingerprint> <pid>`. The machine fingerprint is 8 hex characters of a SHA-256 of the hostname, never the hostname itself, because laptop hostnames can reveal the network and IP address (decided in Task 8).
- **By default it only drops copies that are provably leftovers:** made on this machine by a process that no longer exists. Copies that may still be in use (process alive, another machine, or no note) are kept, so `clean` can never break a running test (decided in Task 8).
- `--older-than DURATION` also drops copies older than that, whoever made them.
- `--templates` also drops the templates.
- It matches only the exact name shapes freshtestdb_pg creates for this project, never other projects' databases.
- Prints every database it drops, and how many it kept.

**`freshtestdb_pg version`** prints the version.

## Configuration
Settings are applied in this order, later ones winning: defaults, then `freshtestdb.yaml` in the current directory, then `FRESHTESTDB_*` environment variables, then flags.

```yaml
# freshtestdb.yaml — all keys optional except server
server: postgres://postgres:pg@localhost:5432/postgres   # env FRESHTESTDB_SERVER, flag --server
project: myapp              # default: current directory name
migrations: ./migrations    # folder of *.sql files, applied in lexical order
migrate_cmd: ""             # alternative to migrations, e.g. "alembic upgrade head"
watch: []                   # extra globs hashed when using migrate_cmd, e.g. ["alembic/versions/*.py"]
seed: ./seed.sql            # optional
env: DATABASE_URL           # name of the variable passed to the command
```
Validation:
- `server` is required.
- `migrations` and `migrate_cmd` can't both be set.
- `migrate_cmd` without `watch` prints a warning: "template only rebuilds when migrate_cmd text changes".

## Tech Stack
- Go 1.23 (local toolchain go1.23.2, darwin/arm64)
- `github.com/jackc/pgx/v5`: Postgres driver. Pin a version whose `go.mod` allows Go 1.23.
- `go.yaml.in/yaml/v3`: config file. This is the YAML organisation's maintained fork; the original `gopkg.in/yaml.v3` was archived in April 2025 (decided in Task 6).
- Standard library for everything else: `flag`, `os/exec`, `os/signal`, `crypto/sha256`, `log/slog`

## Commands
```
Build:             go build -o bin/freshtestdb_pg .
Unit tests:        go test ./...
Integration DB:    docker run -d --name freshtestdb-pg -e POSTGRES_PASSWORD=pg -p 55432:5432 postgres:17
Integration tests: FRESHTESTDB_TEST_SERVER=postgres://postgres:pg@localhost:55432/postgres go test ./...
Vet:               go vet ./...
Format:            gofmt -l . (must print nothing)
Benchmark:         FRESHTESTDB_TEST_SERVER=… go test -run '^$' -bench . ./...
```

## Project Structure
```
main.go            → starts the program: passes the arguments and stamped version to internal/cli
internal/cli/      → run, clean and version commands; exit codes; signal handling
internal/config/   → load and validate freshtestdb.yaml, env vars and flags; project-name sanitizing
internal/template/ → fingerprinting, advisory lock, build, rename, prune; migrate_cmd (migrate.go)
internal/pgdb/     → Postgres helpers: create/copy/drop/exists/list; "who made this database" notes
internal/testutil/ → helpers shared by tests: test server, sample project, leftover checks, fake child
e2e/               → black-box tests that build and drive the real binary
*_test.go          → unit and integration tests beside the code they test
testdata/          → sample migrations and seed used by tests
SPEC.md            → this file
```
Laid out per Go's official module-layout guide (go.dev/doc/modules/layout): `main.go` at the root so `go install` keeps its path, the code in `internal/` so it can be refactored freely, black-box tests in `e2e/`. No `cmd/` (single command) and no `pkg/` (no public library yet). Decided 2026-12-16.

## Code Style
- Format with `gofmt`, check with `go vet`. Errors are wrapped with context, using `%w`. No panics outside `main`.
- `context.Context` is the first parameter of anything that does I/O.
- Database names are always quoted with `pgx.Identifier{name}.Sanitize()`, never built by joining strings.
- All logs go to stderr with a `freshtestdb_pg:` prefix, so stdout belongs to the child process.

```go
// createCopy clones the template into a new database and returns its name.
func createCopy(ctx context.Context, conn *pgx.Conn, project, template string) (string, error) {
	name := fmt.Sprintf("freshtestdb_%s_%s", project, randSuffix())
	sql := fmt.Sprintf("CREATE DATABASE %s TEMPLATE %s",
		pgx.Identifier{name}.Sanitize(), pgx.Identifier{template}.Sanitize())
	if _, err := conn.Exec(ctx, sql); err != nil {
		return "", fmt.Errorf("create copy of %s: %w", template, err)
	}
	return name, nil
}
```

## Testing Strategy
- **Unit tests** (always run, no database):
  - hash stability and sensitivity: the same input gives the same hash; changing any file changes it
  - config precedence and validation
  - project-name sanitizing
  - exit-code mapping
- **Integration tests** (run when `FRESHTESTDB_TEST_SERVER` is set, skipped otherwise), against real Postgres in Docker:
  - template built once and reused
  - rebuilt when a migration changes
  - failed migration leaves no build database behind
  - copy dropped after the child exits 0, exits non-zero, gets SIGINT and gets SIGTERM
  - two concurrent runs build the template only once
  - `clean` drops leftover copies
- **End-to-end test:** build the binary and run `freshtestdb_pg run -- sh -c '<psql query>'` against `testdata/`. Check that the seeded row is visible and the exit code passes through.
- **Benchmark:** a `testdata` project with 50 migrations and a seed of about 10k rows. Measure *migrate + seed from scratch* against *copy template + drop*. Results go in the README.
- No coverage percentage target. Every success criterion below has at least one test.

## Boundaries
- **Always:**
  - run `gofmt`, `go vet` and `go test ./...` before calling a task done
  - quote identifiers with `pgx.Identifier`
  - clean up databases that freshtestdb_pg created
  - keep stdout for the child process
- **Ask first:**
  - adding any dependency beyond pgx and go.yaml.in/yaml/v3
  - upgrading the Go version
  - changing the exit-code convention or the database naming scheme
  - adding subcommands or flags not in this spec
- **Never:**
  - touch databases that don't match `freshtestdb_<project>_*`
  - drop anything in `clean` without printing it
  - log connection strings with passwords
  - commit credentials (`freshtestdb.yaml` in `testdata` uses Docker defaults only)
  - remove or skip failing tests to get green

## Success Criteria
1. `freshtestdb_pg run -- <cmd>` runs `<cmd>` with `DATABASE_URL` pointing at a fresh copy that contains every migration and the seed.
2. After the first build, freshtestdb_pg's overhead (copy plus drop) is **under 1 second** for the benchmark project on local Docker Postgres, and the README shows it is faster than migrate plus seed. The exact numbers are recorded.
3. The template is rebuilt if and only if a hashed input changes.
4. No `freshtestdb_<project>_*` copy remains after the child exits normally, exits non-zero, gets SIGINT or gets SIGTERM. `kill -9` leftovers are removed by `freshtestdb_pg clean`.
5. The exit code equals the child's exit code. freshtestdb_pg's own failures exit 125 with a one-line reason on stderr.
6. Two `freshtestdb_pg run` processes started at the same time on an empty server both succeed, and the template is built once.
7. A failed migration exits 125, names the failing file and the Postgres error, and leaves no build database behind.
8. All tests pass; `gofmt -l .` and `go vet ./...` are clean.
9. The README has install instructions, a 30-second quickstart, the config reference and the benchmark results.

## Out of Scope (Deferred)
- **Warm pool of copies:** v2, only if benchmarks show copying is slow for real projects.
- **One database per parallel worker** (`--copies N`): v2. pytest-xdist and `go test -p` users will ask for it.
- **Postgres protocol proxy:** v2. A lot of protocol work; the core has to be proven first.
- **HTTP API or long-running service:** not needed when a command does the job.
- **Importable Go library API:** v2. The code is already split into packages under `internal/`; making one public means moving it out of `internal/`.
- **Templates from sampled, anonymized production data:** v3, a project of its own.
- **Starting Postgres for the user:** Docker Compose and CI services already do this.
- **Windows support:** v2. v1 doesn't build on Windows: `processGone` uses `syscall.Kill`, which is Unix-only. A Windows version of that one function would make it build; signal handling would still need testing there.
- **Stable machine ID for `clean`:** v2. Laptop hostnames change between networks, so leftovers from before a network switch look like "another machine" and need `clean --older-than`. A stable ID (`/etc/machine-id` on Linux, the hardware UUID on macOS) would fix that, at the cost of per-OS code.
- **Databases other than Postgres:** template copying is a Postgres feature.

## Open Questions
1. ~~Name and module path.~~ **Decided:** `freshtestdb_pg`, in `github.com/Nebu0528/data_tools/freshtestdb_pg`.
2. **Go version.** Stay on 1.23 and pin older pgx, or upgrade to the current Go release first? Upgrading is simpler if the latest pgx requires it.
3. **Migration modes in v1.** Ship both a SQL folder and `migrate_cmd` (recommended, since most teams use Alembic, Rails or golang-migrate), or only the SQL folder?
4. **License.** MIT or Apache 2.0?
