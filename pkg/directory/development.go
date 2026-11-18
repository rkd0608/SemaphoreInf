package directory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

// ApplyDevelopmentSchema applies repository-owned simple DDL files to a disposable database.
// This is explicit local bootstrap, not a production migration/version/rollback framework.
func (p *PgLedger) ApplyDevelopmentSchema(ctx context.Context, migrationDir string) error {
	for _, name := range []string{"0001_sessions_init.sql", "0002_activation.sql", "0003_checkpoints.sql"} {
		data, err := os.ReadFile(filepath.Join(migrationDir, name))
		if err != nil {
			return err
		}
		var stripped []string
		for _, line := range strings.Split(string(data), "\n") {
			if i := strings.Index(line, "--"); i >= 0 {
				line = line[:i]
			}
			stripped = append(stripped, line)
		}
		for _, statement := range strings.Split(strings.Join(stripped, "\n"), ";") {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			if _, err = p.pool.Exec(ctx, statement); err != nil {
				return err
			}
		}
	}
	return nil
}
