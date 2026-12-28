package migration

import (
	"embed"
	"fmt"
	"strings"

	"gorm.io/gorm"
)

//go:embed sql/*.sql sql/0.2.0/*.sql
var releaseSQL embed.FS

// applyReleaseSQL executes the fixed SQL for one release on the caller's
// transaction. The caller also records the release version on that transaction.
func applyReleaseSQL(tx *gorm.DB, version string) error {
	return applyReleaseSQLFile(tx, "sql/"+version+".sql")
}

func applyReleaseSQLFile(tx *gorm.DB, name string) error {
	script, err := releaseSQL.ReadFile(name)
	if err != nil {
		return fmt.Errorf("read migration SQL %s: %w", name, err)
	}
	content := strings.TrimSpace(string(script))
	if content == "" {
		return nil
	}
	if !strings.HasSuffix(content, ";") {
		return fmt.Errorf("migration SQL %s must end with a semicolon", name)
	}
	if err := tx.Exec(content).Error; err != nil {
		return fmt.Errorf("execute migration SQL %s: %w", name, err)
	}
	return nil
}
