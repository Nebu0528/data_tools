package template

import (
	"context"
	"fmt"
	"os"
	"os/exec"

	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/config"
	"github.com/Nebu0528/data_tools/freshtestdb_pg/internal/pgdb"
)

// runMigrateCmd runs the user's migration tool against the build database, through the
// shell so pipes, && and quoting work as expected. Its output goes to stderr, so the
// test command's stdout stays clean. The command text is never printed: it may contain a password.
func runMigrateCmd(ctx context.Context, cfg config.Config, db string) error {
	dbURL, err := pgdb.WithDatabase(cfg.Server, db)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "freshtestdb_pg: running migrate_cmd")

	// CommandContext stops the tool if the run is interrupted (Ctrl-C cancels ctx).
	cmd := exec.CommandContext(ctx, "sh", "-c", cfg.MigrateCmd)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.Env = append(os.Environ(), cfg.Env+"="+dbURL, "FRESHTESTDB_DATABASE="+db)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("migrate_cmd failed: %w", err) // e.g. "migrate_cmd failed: exit status 3"
	}
	return nil
}
