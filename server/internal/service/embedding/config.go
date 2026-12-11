package embedding

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"

	"qingqiu-world-server/internal/database"
	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/llm"

	"gorm.io/gorm"
)

var ErrConflict = errors.New("embedding operation conflicts with the current configuration or task")
var ErrInvalidConfig = errors.New("invalid embedding configuration")

type ConfigFields struct {
	BaseURL             string `json:"base_url"`
	ModelID             string `json:"model_id"`
	APIKey              string `json:"api_key"`
	Name                string `json:"name"`
	RequestedDimensions *int   `json:"requested_dimensions"`
	BatchSize           *int   `json:"batch_size"`
}

var probes = struct {
	sync.Mutex
	locks map[int64]*sync.Mutex
}{locks: make(map[int64]*sync.Mutex)}

func probeLock(id int64) *sync.Mutex {
	probes.Lock()
	defer probes.Unlock()
	if probes.locks[id] == nil {
		probes.locks[id] = &sync.Mutex{}
	}
	return probes.locks[id]
}

func configurationError(err error) model.EmbeddingError {
	var upstream *llm.EmbeddingHTTPError
	if errors.As(err, &upstream) {
		return model.EmbeddingError{Status: upstream.Status, Body: upstream.Body}
	}
	if err != nil {
		return model.EmbeddingError{Message: err.Error(), Body: []byte{}}
	}
	return model.EmbeddingError{Body: []byte{}}
}

func errorUpdates(prefix string, issue model.EmbeddingError) map[string]any {
	if issue.Body == nil {
		issue.Body = []byte{}
	}
	return map[string]any{prefix + "status": issue.Status, prefix + "body": issue.Body, prefix + "message": issue.Message}
}

func validateBatchSize(size int) error {
	if size < 1 {
		return fmt.Errorf("%w: batch size must be a positive integer", ErrInvalidConfig)
	}
	return nil
}

// SaveConfiguration commits a draft and reports automatic probe outcomes on it.
func SaveConfiguration(ctx context.Context, id int64, fields ConfigFields) (model.EmbeddingConfig, error) {
	connection := model.EmbeddingConfig{
		BaseURL: strings.TrimRight(strings.TrimSpace(fields.BaseURL), "/"),
		ModelID: strings.TrimSpace(fields.ModelID), APIKey: fields.APIKey,
		Name: strings.TrimSpace(fields.Name),
	}
	if connection.Name == "" {
		return model.EmbeddingConfig{}, fmt.Errorf("%w: configuration name is required", ErrInvalidConfig)
	}
	parsed, err := url.Parse(connection.BaseURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || connection.ModelID == "" {
		return model.EmbeddingConfig{}, fmt.Errorf("%w: base URL and model ID are required", ErrInvalidConfig)
	}
	if fields.RequestedDimensions != nil {
		if *fields.RequestedDimensions <= 0 {
			return model.EmbeddingConfig{}, fmt.Errorf("%w: dimensions must be positive", ErrInvalidConfig)
		}
		connection.RequestedDimensions = *fields.RequestedDimensions
	}
	if fields.BatchSize != nil {
		if err := validateBatchSize(*fields.BatchSize); err != nil {
			return model.EmbeddingConfig{}, err
		}
		connection.BatchSize = *fields.BatchSize
	}
	var saved model.EmbeddingConfig
	var needsProbe bool
	err = database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if id == 0 {
			saved = connection
			saved.ProbeStatus = model.EmbeddingUnprobed
			needsProbe = true
			return tx.Create(&saved).Error
		}
		if err := tx.Where("deleted = ?", false).First(&saved, id).Error; err != nil {
			return err
		}
		if saved.Frozen {
			return ErrConflict
		}
		needsProbe = !sameParameters(saved, connection)
		updates := map[string]any{"base_url": connection.BaseURL, "model_id": connection.ModelID,
			"api_key": connection.APIKey, "name": connection.Name, "requested_dimensions": connection.RequestedDimensions}
		if fields.BatchSize != nil {
			updates["batch_size"] = connection.BatchSize
		}
		if needsProbe {
			updates["embedding_dimension"] = 0
			updates["probe_status"] = model.EmbeddingUnprobed
			for key, val := range errorUpdates("probe_error_", model.EmbeddingError{}) {
				updates[key] = val
			}
		}
		if err := tx.Model(&saved).Updates(updates).Error; err != nil {
			return err
		}
		return tx.First(&saved, saved.ID).Error
	})
	if err != nil {
		return model.EmbeddingConfig{}, err
	}
	if !needsProbe {
		return saved, nil
	}
	probed, err := probe(ctx, saved.ID, &saved)
	if err != nil {
		// The save has committed even when the probe cannot record its outcome.
		applogger.Error("Embedding automatic probe did not complete", "config_id", saved.ID, "error", err)
		saved.ProbeError.Message = "Embedding probe did not complete"
		return saved, nil
	}
	return probed, nil
}

// UpdateBatchSize changes request scheduling without invalidating a probe or
// changing the vector generation, including for frozen configurations.
func UpdateBatchSize(ctx context.Context, id int64, size int) (model.EmbeddingConfig, error) {
	if err := validateBatchSize(size); err != nil {
		return model.EmbeddingConfig{}, err
	}
	var config model.EmbeddingConfig
	err := database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("deleted = ?", false).First(&config, id).Error; err != nil {
			return err
		}
		return tx.Model(&config).Update("batch_size", size).Error
	})
	return config, err
}

func sameParameters(a, b model.EmbeddingConfig) bool {
	return a.ModelID == b.ModelID && a.BaseURL == b.BaseURL && a.APIKey == b.APIKey &&
		a.RequestedDimensions == b.RequestedDimensions
}

// ProbeConfiguration returns the saved outcome of verifying a configuration.
func ProbeConfiguration(ctx context.Context, id int64) (model.EmbeddingConfig, error) {
	return probe(ctx, id, nil)
}

func probe(ctx context.Context, id int64, expected *model.EmbeddingConfig) (model.EmbeddingConfig, error) {
	lock := probeLock(id)
	lock.Lock()
	defer lock.Unlock()
	var snapshot model.EmbeddingConfig
	if err := database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("deleted = ?", false).First(&snapshot, id).Error; err != nil {
			return err
		}
		if expected != nil && !sameParameters(snapshot, *expected) {
			return ErrConflict
		}
		updates := errorUpdates("probe_error_", model.EmbeddingError{})
		updates["probe_status"] = model.EmbeddingUnprobed
		return tx.Model(&snapshot).Updates(updates).Error
	}); err != nil {
		return model.EmbeddingConfig{}, err
	}
	dimension, probeErr := clientFor(snapshot).Probe(ctx)
	err := database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current model.EmbeddingConfig
		if err := tx.Where("deleted = ?", false).First(&current, id).Error; err != nil {
			return err
		}
		if !sameParameters(snapshot, current) {
			return ErrConflict
		}
		updates := errorUpdates("probe_error_", configurationError(probeErr))
		updates["probe_status"] = model.EmbeddingProbeFailed
		if probeErr == nil {
			updates["probe_status"] = model.EmbeddingProbePassed
			if current.EmbeddingDimension == 0 {
				updates["embedding_dimension"] = dimension
			}
		}
		if err := tx.Model(&current).Updates(updates).Error; err != nil {
			return err
		}
		return tx.First(&snapshot, id).Error
	})
	if err != nil {
		return model.EmbeddingConfig{}, err
	}
	return snapshot, nil
}

// DeleteConfiguration retires a configuration without reusing its identity.
func DeleteConfiguration(ctx context.Context, id int64) error {
	return database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var settings model.EmbeddingSettings
		if err := tx.First(&settings, 1).Error; err != nil {
			return err
		}
		if settings.ServingConfigID() == id {
			return ErrConflict
		}
		if settings.ActiveSwitchTaskID != 0 {
			var task model.EmbeddingSwitchTask
			if err := tx.First(&task, settings.ActiveSwitchTaskID).Error; err != nil {
				return err
			}
			if task.TargetConfigID == id {
				return ErrConflict
			}
		}
		result := tx.Model(&model.EmbeddingConfig{}).Where("id = ? AND deleted = ?", id, false).Update("deleted", true)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}
