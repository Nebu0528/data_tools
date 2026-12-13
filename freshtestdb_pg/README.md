# freshtestdb_pg

**A fresh Postgres database for every test run, already migrated and seeded, in milliseconds.**

```bash
freshtestdb_pg run -- pytest
```

freshtestdb_pg builds a *template* database from your migrations and seed data once.
Then, for every test run, it copies that template into a new database, hands it to your
test command as `DATABASE_URL`, and deletes it when the command finishes. Your tests get a
clean database every time, without waiting for migrations and without sharing data with
other runs.

- **No code changes.** It wraps the test command you already have. Any language, any test runner.
- **Fast.** Copying a template takes tens of milliseconds, even when running every migration takes much longer (see [Benchmarks](#benchmarks)).
- **Always cleans up.** It cleans up whether your tests pass, fail, crash, or are stopped with Ctrl-C.
- **One small binary.** No services, nothing installed into your project.

## Install

Requires Go 1.25 or newer:

```bash
go install github.com/Nebu0528/data_tools/freshtestdb_pg@latest
```

You also need a Postgres 13+ server you can reach, and a user allowed to create databases (`CREATEDB`).

## Quickstart (30 seconds)

1. Start a throwaway Postgres (skip this if you already have one):
   ```bash
   docker run -d --name freshtestdb-pg -e POSTGRES_PASSWORD=pg -p 55432:5432 postgres:17
   ```
2. In your project, create `freshtestdb.yaml`:
   ```yaml
   server: postgres://postgres:pg@localhost:55432/postgres
   migrations: ./migrations      # a folder of .sql files, applied in name order
   seed: ./seed.sql              # optional
   ```
3. Run your tests through it:
   ```bash
   freshtestdb_pg run -- pytest
   ```
   The first run builds the template. Every run after that copies it.

## How it works

1. **Fingerprint:** it hashes your migrations, seed and watched files. The template is named after that hash.
2. **Build once:** if no template with that name exists, it applies the migrations and seed to a temporary database, then renames it into place. A half-built template can never be used.
3. **Copy per run:** `CREATE DATABASE … TEMPLATE …` copies the files directly, without re-running any SQL.
4. **Clean up:** the copy is dropped when your command exits, for any reason.

Change a migration and the hash changes, so the next run builds a new template. The 3 newest templates per project are kept, so switching between git branches doesn't rebuild every time.

## Using a migration tool

If your migrations live in a tool rather than plain `.sql` files, use `migrate_cmd` and
tell freshtestdb_pg which files to watch:

```yaml
server: postgres://postgres:pg@localhost:55432/postgres
migrate_cmd: alembic upgrade head
watch: ["alembic/versions/*.py"]
seed: ./seed.sql
```

| Tool | `migrate_cmd` | `watch` |
|---|---|---|
| Alembic | `alembic upgrade head` | `["alembic/versions/*.py"]` |
| golang-migrate | `migrate -path migrations -database "$DATABASE_URL" up` | `["migrations/*.sql"]` |
| Rails | `bin/rails db:schema:load` | `["db/schema.rb"]` |
| Prisma | `npx prisma migrate deploy` | `["prisma/migrations/*/migration.sql"]` |

These commands come from each tool's own documentation. This project's tests cover plain
`.sql` folders and a `psql`-based `migrate_cmd`, not each tool above.

`migrate_cmd` runs through `sh`, with `DATABASE_URL` pointing at the template being built.
Its output goes to stderr.

## Examples

```bash
freshtestdb_pg run -- pytest -x
freshtestdb_pg run -- go test ./...
freshtestdb_pg run -- npm test
```

**dbt:** dbt reads connection details from `profiles.yml`, not `DATABASE_URL`. Use the database name freshtestdb_pg sets:

```yaml
# profiles.yml
my_project:
  outputs:
    ci:
      type: postgres
      host: localhost
      port: 55432
      user: postgres
      password: "{{ env_var('PGPASSWORD') }}"
      dbname: "{{ env_var('FRESHTESTDB_DATABASE') }}"   # the fresh copy
      schema: public
```
```bash
export PGPASSWORD=pg    # the password in your server URL; the profile above reads it
freshtestdb_pg run -- dbt build --target ci
```

## Configuration

Settings are read in this order, each overriding the one before: built-in defaults → `freshtestdb.yaml` in the current folder → environment variables → flags.

| `freshtestdb.yaml` | Environment variable | Flag | Default | Meaning |
|---|---|---|---|---|
| `server` | `FRESHTESTDB_SERVER` | `--server` | *(required)* | Postgres server URL, `postgres://…` |
| `project` | `FRESHTESTDB_PROJECT` | `--project` | current folder name | Used in database names |
| `migrations` | `FRESHTESTDB_MIGRATIONS` | `--migrations` | *(none)* | Folder of `*.sql` files, applied in name order |
| `migrate_cmd` | `FRESHTESTDB_MIGRATE_CMD` | `--migrate-cmd` | *(none)* | Migration tool command, instead of `migrations` |
| `watch` | — | — | *(none)* | List of file patterns that trigger a rebuild |
| `seed` | `FRESHTESTDB_SEED` | `--seed` | *(none)* | SQL file applied after migrations |
| `env` | `FRESHTESTDB_ENV` | `--env` | `DATABASE_URL` | Variable name your command receives |

Your command also receives `FRESHTESTDB_DATABASE`, the copy's database name.

**Keep passwords out of git.** If `freshtestdb.yaml` contains a password, add it to `.gitignore`.
Or commit the file without `server`, and set `FRESHTESTDB_SERVER` locally and in CI.
freshtestdb_pg never prints the server URL.

## Commands

| Command | What it does |
|---|---|
| `freshtestdb_pg run [flags] -- <command>` | Run a command with a fresh database |
| `freshtestdb_pg clean [--older-than 1h] [--templates]` | Remove leftover databases (see below) |
| `freshtestdb_pg version` | Print the version |

**Exit codes:**
- `run` passes through your command's exit code
- **125** means freshtestdb_pg itself failed, e.g. server unreachable or a broken migration (the message names the file and line)
- **130** / **143** mean the run was stopped by Ctrl-C / SIGTERM

**`clean`:** a run that is killed with `kill -9`, or loses power, can't clean up after itself.
`clean` removes those leftovers. By default it only removes copies whose process is
provably gone on this machine, so it never breaks a test that's still running.
`--older-than 1h` also removes old copies from other machines, and `--templates` removes the templates.

## Benchmarks

Apple M2, Postgres 17 in Docker. 50 migrations (tables, foreign keys, indexes).
Median of 10 runs × 3.

| Seed size | Migrate + seed from scratch | Copy template (freshtestdb_pg) | Faster by |
|---|---|---|---|
| 10,000 rows | ~169 ms | ~53 ms | ~3x |
| 100,000 rows | ~477 ms | ~77 ms | ~6x |

The gap grows with the amount of seed data. It grows further with migration tools that
start up slowly, which these numbers don't include. Run the benchmarks yourself with:

```bash
FRESHTESTDB_TEST_SERVER=postgres://postgres:pg@localhost:55432/postgres \
  go test -run '^$' -bench . -benchtime 10x ./...
```

## Limitations

- **Postgres 13+, macOS and Linux only.** It doesn't build on Windows yet.
- **`migrate_cmd` runs a shell command from `freshtestdb.yaml`.** Only run freshtestdb_pg in projects you trust, as you would `make` or `npm test`.
- **Migrations run inside a transaction each.** Files that manage their own transactions, or use `CREATE INDEX CONCURRENTLY`, won't work with `migrations:`. Use `migrate_cmd` instead.
- **Ctrl-C reaches your command directly** from the terminal, and isn't forwarded a second time, so tools like pytest can shut down cleanly. To stop only freshtestdb_pg from a script, send `SIGTERM`; that one is forwarded.
- **`watch` patterns support `*` and `?`,** but not `**`.
- **Switching networks** can change your laptop's hostname, so `clean` treats leftovers from before the switch as "another machine". Use `clean --older-than 1h`.

## Development

```bash
docker run -d --name freshtestdb-pg -e POSTGRES_PASSWORD=pg -p 55432:5432 postgres:17
FRESHTESTDB_TEST_SERVER=postgres://postgres:pg@localhost:55432/postgres go test -race ./...
```

Without `FRESHTESTDB_TEST_SERVER`, the database tests skip themselves, so `go test ./...` always works.

## License

MIT. See [LICENSE](../LICENSE).
