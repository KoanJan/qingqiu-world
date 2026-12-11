package scripts

import (
	"qingqiu-world-server/internal/model"

	"gorm.io/gorm"
)

// Convert8 gives existing configurations the schema default of one input.
// A replay of step 5 may already have created the column from the current model.
func Convert8(tx *gorm.DB, _ string) error {
	config := &model.EmbeddingConfig{}
	if tx.Migrator().HasColumn(config, "BatchSize") {
		return nil
	}
	return tx.Migrator().AddColumn(config, "BatchSize")
}
