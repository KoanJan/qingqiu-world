package scripts

import (
	"fmt"
	"strings"

	"qingqiu-world-server/internal/model"

	"gorm.io/gorm"
)

// Convert6 backfills names on configurations that predate required names.
func Convert6(tx *gorm.DB, _ string) error {
	var configs []model.EmbeddingConfig
	if err := tx.Select("id", "name", "model_id").Find(&configs).Error; err != nil {
		return err
	}
	for _, config := range configs {
		// Match save validation, including Unicode whitespace. An incomplete
		// legacy configuration without a model ID can still be filled in later.
		if strings.TrimSpace(config.Name) != "" || strings.TrimSpace(config.ModelID) == "" {
			continue
		}
		if err := tx.Model(&config).UpdateColumn("name", config.ModelID).Error; err != nil {
			return fmt.Errorf("backfill embedding configuration %d name: %w", config.ID, err)
		}
	}
	return nil
}
