package embedding

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"

	"qingqiu-world-server/internal/database"
	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/model"

	"gorm.io/gorm"
)

const rebuildTimeoutRetries = 2

type rebuildEntry struct {
	item    model.EmbeddingRebuildItem
	source  Source
	vectors [][]float32
	err     error
}

type rebuildInput struct {
	entry *rebuildEntry
	part  int
}

func readRebuildSource(db *gorm.DB, kind model.EmbeddingSourceKind, id int64) (Source, error) {
	s, err := ReadSource(db, kind, id)
	if event := s.missingEventReference; event != nil {
		applogger.Warn("Skipping embedding rebuild for event with missing source",
			"event_id", event.ID, "event_type", event.EventType, "ref_id", event.RefID)
		return s, nil
	}
	return s, err
}

func work(ctx context.Context, task model.EmbeddingSwitchTask, kb KBStorage) (bool, error) {
	db := database.DB.WithContext(ctx)
	config, entries, err := claimRebuildBatch(db, task)
	if err != nil || len(entries) == 0 {
		return false, err
	}
	generateRebuildVectors(ctx, db, kb, task.ID, config, entries)
	for i := range entries {
		entry := &entries[i]
		if entry.item.SourceKind == model.EmbeddingKBChunk && entry.err == nil && !entry.incomplete() {
			entry.err = storeRebuildChunk(ctx, db, kb, task, *entry)
		}
	}
	failed, err := commitRebuildBatch(db, task, entries)
	if err != nil && ctx.Err() == nil {
		// A failed result transaction must not strand any claimed rows.
		resetErr := rebuildBatchRows(db, task.ID, entries, model.EmbeddingRunning).
			Update("state", model.EmbeddingPending).Error
		err = errors.Join(err, resetErr)
	}
	if err == nil && failed {
		notifySwitchStatus()
	}
	return true, err
}

func claimRebuildBatch(db *gorm.DB, task model.EmbeddingSwitchTask) (model.EmbeddingConfig, []rebuildEntry, error) {
	var config model.EmbeddingConfig
	var entries []rebuildEntry
	err := db.Transaction(func(tx *gorm.DB) error {
		_, current, err := currentTask(tx)
		if err != nil || current.ID != task.ID || current.Phase != model.EmbeddingBuilding {
			return err
		}
		if err := tx.First(&config, task.TargetConfigID).Error; err != nil {
			return err
		}
		if err := validateBatchSize(config.BatchSize); err != nil {
			return err
		}
		var items []model.EmbeddingRebuildItem
		if err := tx.Where("task_id=? AND state=?", task.ID, model.EmbeddingPending).
			Order("id").Limit(config.BatchSize).Find(&items).Error; err != nil || len(items) == 0 {
			return err
		}
		entries = make([]rebuildEntry, len(items))
		for i, item := range items {
			entry := &entries[i]
			entry.item = item
			entry.source, entry.err = readRebuildSource(tx, item.SourceKind, item.SourceID)
			if item.Action == model.EmbeddingRemove {
				entry.source.Parts = nil
			}
		}
		return rebuildBatchRows(tx, task.ID, entries, model.EmbeddingPending).Update("state", model.EmbeddingRunning).Error
	})
	return config, entries, err
}

func rebuildBatchRows(db *gorm.DB, taskID int64, entries []rebuildEntry, state model.EmbeddingItemState) *gorm.DB {
	// The claim takes consecutive Pending rows for this task in ID order.
	return db.Model(&model.EmbeddingRebuildItem{}).
		Where("task_id=? AND state=? AND id BETWEEN ? AND ?", taskID, state, entries[0].item.ID, entries[len(entries)-1].item.ID)
}

func generateRebuildVectors(ctx context.Context, db *gorm.DB, kb KBStorage, taskID int64, config model.EmbeddingConfig, entries []rebuildEntry) {
	var inputs []rebuildInput
	for i := range entries {
		entry := &entries[i]
		parts := entry.source.Parts
		if entry.err != nil || len(parts) == 0 {
			continue
		}
		if entry.item.SourceKind == model.EmbeddingKBChunk {
			reused, err := kb.Matches(ctx, entry.item.KBID, config.ID, entry.item.SourceID, Fingerprint(parts[0]), config.EmbeddingDimension)
			entry.err = err
			if err != nil || reused {
				continue
			}
			entry.vectors = make([][]float32, len(parts))
		} else {
			entry.vectors, entry.err = reusableMainVectors(db, config, entry.source)
		}
		for part, vector := range entry.vectors {
			if vector == nil {
				inputs = append(inputs, rebuildInput{entry: entry, part: part})
			}
		}
	}
	if len(inputs) == 0 {
		return
	}
	client := clientFor(config)
	for batch := range slices.Chunk(inputs, config.BatchSize) {
		texts := make([]string, len(batch))
		for i, input := range batch {
			texts[i] = input.entry.source.Parts[input.part]
		}
		vectors, err := embedRebuildBatch(ctx, db, taskID, client.Embed, texts)
		if err != nil {
			for _, input := range batch {
				input.entry.err = err
			}
			return
		}
		for i, input := range batch {
			input.entry.vectors[input.part] = vectors[i]
		}
	}
}

func embedRebuildBatch(ctx context.Context, db *gorm.DB, taskID int64,
	embed func(context.Context, []string) ([][]float32, error), texts []string) ([][]float32, error) {
	for retries := 0; ; retries++ {
		// The client logs each failed request, including attempts retried here.
		vectors, err := embed(ctx, texts)
		if err == nil || retries == rebuildTimeoutRetries || ctx.Err() != nil {
			return vectors, err
		}
		var networkError net.Error
		if !errors.As(err, &networkError) || !networkError.Timeout() {
			return nil, err
		}
		// A timeout can give the user time to cancel the switch.
		_, task, checkErr := currentTask(db)
		if checkErr != nil {
			applogger.Error("Check embedding rebuild before retry", "task_id", taskID, "error", checkErr)
			return nil, err
		}
		if task.ID != taskID || task.Phase != model.EmbeddingBuilding {
			return nil, err
		}
	}
}

func (e rebuildEntry) incomplete() bool {
	return slices.ContainsFunc(e.vectors, func(vector []float32) bool { return vector == nil })
}

func storeRebuildChunk(ctx context.Context, db *gorm.DB, kb KBStorage, task model.EmbeddingSwitchTask, entry rebuildEntry) error {
	var vector []float32
	var fingerprint string
	if len(entry.source.Parts) > 0 {
		if len(entry.vectors) == 0 {
			return nil // The existing candidate vector matched the snapshot.
		}
		vector = entry.vectors[0]
		fingerprint = Fingerprint(entry.source.Parts[0])
	}
	item := entry.item
	if gone, err := deletedKB(db, task.ID, item.KBID); gone || err != nil {
		return err
	}
	err := kb.Store(ctx, item.KBID, task.TargetConfigID, item.SourceID, fingerprint, vector)
	if err != nil {
		if gone, lookup := deletedKB(db, task.ID, item.KBID); lookup == nil && gone {
			return nil
		}
	}
	return err
}

func commitRebuildBatch(db *gorm.DB, task model.EmbeddingSwitchTask, entries []rebuildEntry) (bool, error) {
	var failed *rebuildEntry
	err := db.Transaction(func(tx *gorm.DB) error {
		_, current, err := currentTask(tx)
		if err != nil || current.ID != task.ID || current.Phase != model.EmbeddingBuilding {
			return err
		}
		for i := range entries {
			entry := &entries[i]
			var latest model.EmbeddingRebuildItem
			if err := tx.First(&latest, entry.item.ID).Error; err != nil {
				return err
			}
			if latest.NotifyVersion != entry.item.NotifyVersion || (entry.err == nil && entry.incomplete()) {
				// A changed source or unsent input still needs work.
				if err := tx.Model(&latest).Update("state", model.EmbeddingPending).Error; err != nil {
					return err
				}
				continue
			}
			state, err := finishRebuildEntry(tx, task, entry)
			if err != nil {
				return err
			}
			if state == model.EmbeddingItemFailed && failed == nil {
				failed = entry
			}
			if err := tx.Model(&latest).Update("state", state).Error; err != nil {
				return err
			}
		}
		if failed != nil {
			return setTaskError(tx, current, failed.item.ID, failed.err)
		}
		return nil
	})
	return failed != nil, err
}

func finishRebuildEntry(tx *gorm.DB, task model.EmbeddingSwitchTask, entry *rebuildEntry) (model.EmbeddingItemState, error) {
	if entry.err == nil && entry.item.Action != model.EmbeddingRemove {
		snapshot := entry.source
		current, err := readRebuildSource(tx, entry.item.SourceKind, entry.item.SourceID)
		if err != nil {
			entry.err = err
		} else if current.missingEventReference != nil {
			entry.vectors = nil
		} else if current.VersionID != snapshot.VersionID || current.KBID != snapshot.KBID || !slices.Equal(current.Parts, snapshot.Parts) {
			entry.err = fmt.Errorf("embedding source %d changed without a rebuild notification", entry.item.SourceID)
		}
	}
	if entry.err != nil {
		return model.EmbeddingItemFailed, nil
	}
	if entry.item.SourceKind != model.EmbeddingKBChunk {
		return model.EmbeddingItemDone, saveVectors(tx, task.TargetConfigID, entry.source, entry.vectors)
	}
	return model.EmbeddingItemDone, nil
}
