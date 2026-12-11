package dops

import (
	"context"
	"gorm.io/gorm"
	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/embedding"
)

// ListPublicExperiences lists PublicExperiences in pagination
func ListPublicExperiences(offset, limit int) ([]model.PublicExperience, error) {
	var entities []model.PublicExperience
	if err := database.DB.Order("updated_at DESC").Offset(offset).Limit(limit).Find(&entities).Error; err != nil {
		return nil, err
	}
	return entities, nil
}

// DeletePublicExperience removes the ordinary vectors and registers candidate removal atomically.
func DeletePublicExperience(ctx context.Context, id int64) error {
	ctx, release, err := embedding.Begin(ctx)
	if err != nil {
		return err
	}
	defer release()
	return database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := embedding.FilterVectors(ctx, tx, "embedding_config_id").Where("experience_id=?", id).Delete(&model.PublicExperienceVector{}).Error; err != nil {
			return err
		}
		result := tx.Delete(&model.PublicExperience{}, id)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return embedding.RecordSourceChange(tx, model.EmbeddingPublicExperience, id, 0, true)
	})
}
