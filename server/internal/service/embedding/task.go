package embedding

import (
	"context"
	"errors"
	"fmt"
	"time"

	"qingqiu-world-server/internal/database"
	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/notification"

	"gorm.io/gorm"
)

const taskPoll = 250 * time.Millisecond
const scanPage = 128
const cleanupBatch = 512

var wake = make(chan struct{}, 1)

func notify() {
	notifySwitchStatus()
	select {
	case wake <- struct{}{}:
	default:
	}
}

// KBStorage is the candidate storage and index lifecycle owned by the KB module.
type KBStorage interface {
	Store(context.Context, int64, int64, int64, string, []float32) error
	Matches(context.Context, int64, int64, int64, string, int) (bool, error)
	Clean(context.Context, int64, int64) error
	CompleteLegacyVectorRecovery(*gorm.DB) error
	RequestHNSWBuild(int64)
}

// RecordSourceChange participates in the caller's business transaction.
func RecordSourceChange(tx *gorm.DB, kind model.EmbeddingSourceKind, id, kbID int64, remove bool) error {
	if !Managed() {
		return nil
	}
	var task model.EmbeddingSwitchTask
	var settings model.EmbeddingSettings
	if err := tx.First(&settings, 1).Error; err != nil {
		return err
	}
	if settings.ActiveSwitchTaskID == 0 {
		return nil
	}
	if err := tx.First(&task, settings.ActiveSwitchTaskID).Error; err != nil {
		return err
	}
	action := model.EmbeddingGenerate
	if remove {
		action = model.EmbeddingRemove
	}
	if kind == model.EmbeddingKBDeleted {
		if (task.Phase == model.EmbeddingCleaning || task.Phase == model.EmbeddingCancelling) &&
			(kbID <= task.CleanupKBCursorID || kbID > task.CleanupKBUpperID) {
			return nil
		}
		if err := tx.Exec(`INSERT OR IGNORE INTO embedding_rebuild_items 
			(task_id, source_kind, source_id, kb_id, notify_version, action, state) VALUES (?,?,?,?,1,?,?)`,
			task.ID, kind, id, kbID, model.EmbeddingRemove, model.EmbeddingItemDone).Error; err != nil {
			return err
		}
		if task.Phase != model.EmbeddingBuilding && task.Phase != model.EmbeddingFailed {
			return nil
		}
		return tx.Exec(`UPDATE embedding_rebuild_items SET action=?, notify_version=notify_version+1,
			state=CASE WHEN state=? THEN state ELSE ? END WHERE task_id=? AND kb_id=? AND source_kind=?`,
			model.EmbeddingRemove, model.EmbeddingRunning, model.EmbeddingPending, task.ID, kbID, model.EmbeddingKBChunk).Error
	}
	return recordItem(tx, task, kind, id, kbID, action)
}

func recordItem(tx *gorm.DB, task model.EmbeddingSwitchTask, kind model.EmbeddingSourceKind, id, kbID int64, action model.EmbeddingRebuildAction) error {
	if task.Phase != model.EmbeddingBuilding && task.Phase != model.EmbeddingFailed {
		return nil
	}
	return tx.Exec(`INSERT INTO embedding_rebuild_items (task_id, source_kind, source_id, kb_id, notify_version, action, state)
		VALUES (?,?,?,?,1,?,?) ON CONFLICT(task_id,source_kind,source_id) DO UPDATE SET
		notify_version=notify_version+1, action=excluded.action, state=CASE WHEN state=? THEN state ELSE excluded.state END`,
		task.ID, kind, id, kbID, action, model.EmbeddingPending, model.EmbeddingRunning).Error
}

// RecordKBChunks registers the changed visibility of a document's chunks.
func RecordKBChunks(tx *gorm.DB, chunks []model.DocumentChunk, activeRevision int64) error {
	if !Managed() || len(chunks) == 0 {
		return nil
	}
	_, task, err := currentTask(tx)
	if err != nil {
		return err
	}
	if task.ID == 0 {
		return nil
	}
	for _, chunk := range chunks {
		action := model.EmbeddingGenerate
		if chunk.Deleted != 0 || activeRevision == 0 || chunk.RevisionID != activeRevision {
			action = model.EmbeddingRemove
		}
		if err := recordItem(tx, task, model.EmbeddingKBChunk, chunk.ID, chunk.KnowledgeBaseID, action); err != nil {
			return err
		}
	}
	return nil
}

// Activate accepts one background switch, or returns the current matching task.
func Activate(ctx context.Context, id int64) (model.EmbeddingSwitchTask, error) {
	var task model.EmbeddingSwitchTask
	err := database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var s model.EmbeddingSettings
		if err := tx.First(&s, 1).Error; err != nil {
			return err
		}
		if s.ActiveSwitchTaskID != 0 {
			if err := tx.First(&task, s.ActiveSwitchTaskID).Error; err != nil {
				return err
			}
			if task.TargetConfigID == id {
				return nil
			}
			if s.ActiveConfigID == id {
				task = model.EmbeddingSwitchTask{}
				return nil
			}
			return ErrConflict
		}
		if s.ActiveConfigID == id {
			return nil
		}
		var config model.EmbeddingConfig
		if err := tx.Where("deleted = ?", false).First(&config, id).Error; err != nil {
			return err
		}
		if config.ProbeStatus != model.EmbeddingProbePassed || config.EmbeddingDimension <= 0 {
			return ErrConflict
		}
		if err := tx.Model(&config).Update("frozen", true).Error; err != nil {
			return err
		}
		task = model.EmbeddingSwitchTask{FromConfigID: s.ActiveConfigID, TargetConfigID: id, Phase: model.EmbeddingBuilding}
		if err := tx.Create(&task).Error; err != nil {
			return err
		}
		for _, source := range sources {
			var upper int64
			if err := tx.Table(source.table).Select("COALESCE(MAX(id),0)").Scan(&upper).Error; err != nil {
				return err
			}
			if err := tx.Create(&model.EmbeddingRebuildScan{TaskID: task.ID, SourceKind: source.kind, UpperID: upper}).Error; err != nil {
				return err
			}
		}
		return tx.Model(&s).Update("active_switch_task_id", task.ID).Error
	})
	if err == nil {
		notify()
	}
	return task, err
}

func currentTask(db *gorm.DB) (model.EmbeddingSettings, model.EmbeddingSwitchTask, error) {
	var s model.EmbeddingSettings
	var t model.EmbeddingSwitchTask
	err := db.First(&s, 1).Error
	if err == nil && s.ActiveSwitchTaskID != 0 {
		err = db.First(&t, s.ActiveSwitchTaskID).Error
	}
	return s, t, err
}

func cleanupState(db *gorm.DB, t model.EmbeddingSwitchTask, phase model.EmbeddingSwitchPhase) error {
	var upper int64
	if err := db.Raw(`SELECT MAX(COALESCE((SELECT MAX(id) FROM knowledge_bases),0),
		COALESCE((SELECT MAX(kb_id) FROM embedding_rebuild_items WHERE task_id=?),0))`, t.ID).Scan(&upper).Error; err != nil {
		return err
	}
	updates := errorUpdates("error_", model.EmbeddingError{})
	updates["phase"] = phase
	updates["error_item_id"] = 0
	updates["cleanup_kb_upper_id"] = upper
	updates["cleanup_kb_cursor_id"] = 0
	updates["cleanup_main_index"] = 0
	return db.Model(&t).Updates(updates).Error
}

// Cancel switches the task to candidate cleanup before publication.
func Cancel(ctx context.Context, id int64) error {
	err := database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		_, t, err := currentTask(tx)
		if err != nil {
			return err
		}
		if t.ID != id || (t.Phase != model.EmbeddingBuilding && t.Phase != model.EmbeddingFailed) {
			return ErrConflict
		}
		return cleanupState(tx, t, model.EmbeddingCancelling)
	})
	if err == nil {
		notify()
	}
	return err
}

// Retry resumes a failed build or failed cleanup.
func Retry(ctx context.Context, id int64) error {
	err := database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		_, t, err := currentTask(tx)
		if err != nil {
			return err
		}
		if t.ID != id {
			return ErrConflict
		}
		updates := errorUpdates("error_", model.EmbeddingError{})
		updates["error_item_id"] = 0
		switch t.Phase {
		case model.EmbeddingFailed:
			// A failed build has no active claim. Running rows may be left
			// behind if both the result transaction and its reset failed.
			if err := tx.Model(&model.EmbeddingRebuildItem{}).Where("task_id=? AND state IN ?", id,
				[]model.EmbeddingItemState{model.EmbeddingItemFailed, model.EmbeddingRunning}).
				Update("state", model.EmbeddingPending).Error; err != nil {
				return err
			}
			updates["phase"] = model.EmbeddingBuilding
		case model.EmbeddingCleaning, model.EmbeddingCancelling:
			if t.Error.Status == 0 && t.Error.Message == "" {
				return ErrConflict
			}
		default:
			return ErrConflict
		}
		return tx.Model(&t).Updates(updates).Error
	})
	if err == nil {
		notify()
	}
	return err
}

func scan(ctx context.Context, t model.EmbeddingSwitchTask) (bool, error) {
	var advanced bool
	err := database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		_, cur, err := currentTask(tx)
		if err != nil {
			return err
		}
		if cur.ID != t.ID || cur.Phase != model.EmbeddingBuilding {
			return nil
		}
		var step model.EmbeddingRebuildScan
		err = tx.Where("task_id=? AND cursor_id<upper_id", t.ID).Order("source_kind").Take(&step).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		var ids []int64
		if err := tx.Table(specFor(step.SourceKind).table).Where("id>? AND id<=?", step.CursorID, step.UpperID).
			Order("id").Limit(scanPage).Pluck("id", &ids).Error; err != nil {
			return err
		}
		var items []model.EmbeddingRebuildItem
		for _, id := range ids {
			src, err := readRebuildSource(tx, step.SourceKind, id)
			if err != nil {
				return err
			}
			if len(src.Parts) > 0 {
				items = append(items, model.EmbeddingRebuildItem{TaskID: t.ID, SourceKind: step.SourceKind, SourceID: id,
					KBID: src.KBID, NotifyVersion: 1, Action: model.EmbeddingGenerate, State: model.EmbeddingPending})
			}
		}
		for _, item := range items {
			if err := tx.Exec(`INSERT OR IGNORE INTO embedding_rebuild_items
			(task_id,source_kind,source_id,kb_id,notify_version,action,state) VALUES (?,?,?,?,?,?,?)`,
				item.TaskID, item.SourceKind, item.SourceID, item.KBID, item.NotifyVersion, item.Action, item.State).Error; err != nil {
				return err
			}
		}
		cursor := step.UpperID
		if len(ids) == scanPage {
			cursor = ids[len(ids)-1]
		}
		advanced = true
		return tx.Model(&step).Update("cursor_id", cursor).Error
	})
	return advanced, err
}

func setTaskError(tx *gorm.DB, t model.EmbeddingSwitchTask, itemID int64, err error) error {
	updates := errorUpdates("error_", configurationError(err))
	updates["error_item_id"] = itemID
	if t.Phase == model.EmbeddingBuilding {
		updates["phase"] = model.EmbeddingFailed
	}
	return tx.Model(&t).Where("phase=?", t.Phase).Updates(updates).Error
}

func deletedKB(db *gorm.DB, taskID, kbID int64) (bool, error) {
	var count int64
	err := db.Model(&model.EmbeddingRebuildItem{}).Where("task_id=? AND source_kind=? AND source_id=?",
		taskID, model.EmbeddingKBDeleted, kbID).Count(&count).Error
	return count != 0, err
}

func readyToPublish(db *gorm.DB, id int64) (bool, error) {
	var count int64
	if err := db.Model(&model.EmbeddingRebuildScan{}).Where("task_id=? AND cursor_id<upper_id", id).Count(&count).Error; err != nil || count != 0 {
		return false, err
	}
	err := db.Model(&model.EmbeddingRebuildItem{}).Where("task_id=? AND state IN ?", id,
		[]model.EmbeddingItemState{model.EmbeddingPending, model.EmbeddingRunning, model.EmbeddingItemFailed}).Count(&count).Error
	return count == 0, err
}

func publish(ctx context.Context, t model.EmbeddingSwitchTask, kb KBStorage) error {
	ready, err := readyToPublish(database.DB.WithContext(ctx), t.ID)
	if err != nil || !ready {
		return err
	}
	var config model.EmbeddingConfig
	if err = database.DB.WithContext(ctx).First(&config, t.TargetConfigID).Error; err != nil {
		return err
	}
	next := operation{configID: config.ID, providerID: config.ID, client: clientFor(config)}
	window, cancel := context.WithTimeout(ctx, cutoverTimeout)
	defer cancel()
	if !closeAndDrain(window) {
		return nil
	}
	committed := false
	err = database.DB.WithContext(window).Transaction(func(tx *gorm.DB) error {
		s, cur, err := currentTask(tx)
		if err != nil {
			return err
		}
		if cur.ID != t.ID || cur.Phase != model.EmbeddingBuilding || s.ActiveConfigID != t.FromConfigID {
			return nil
		}
		ok, err := readyToPublish(tx, t.ID)
		if err != nil || !ok {
			return err
		}
		if err = cleanupState(tx, cur, model.EmbeddingCleaning); err != nil {
			return err
		}
		if t.FromConfigID == 0 {
			if err = kb.CompleteLegacyVectorRecovery(tx); err != nil {
				return err
			}
		}
		if err = tx.Model(&s).Updates(map[string]any{
			"active_config_id": t.TargetConfigID, "legacy_config_id": 0,
		}).Error; err != nil {
			return err
		}
		committed = true
		return nil
	})
	if err != nil && committed {
		// Do not admit requests until the durable result of an ambiguous commit is known.
		for ctx.Err() == nil {
			var s model.EmbeddingSettings
			if database.DB.WithContext(ctx).First(&s, 1).Error == nil {
				committed = s.ActiveConfigID == t.TargetConfigID
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(taskPoll):
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if committed {
		openGate(&next)
		notifySwitchStatus()
		kb.RequestHNSWBuild(config.ID)
	} else {
		openGate(nil)
	}
	if errors.Is(window.Err(), context.DeadlineExceeded) {
		return nil
	}
	return err
}

func clean(ctx context.Context, t model.EmbeddingSwitchTask, kb KBStorage) error {
	target := t.FromConfigID
	if t.Phase == model.EmbeddingCancelling {
		target = t.TargetConfigID
	}
	tables := []string{"event_vectors", "daily_memory_vectors", "cognitive_memory_vectors", "cognitive_memory_version_vectors", "agent_experience_vectors", "public_experience_vectors"}
	db := database.DB.WithContext(ctx)
	if t.CleanupMainIndex < len(tables) {
		table := tables[t.CleanupMainIndex]
		return db.Transaction(func(tx *gorm.DB) error {
			result := tx.Exec("DELETE FROM "+table+" WHERE rowid IN (SELECT rowid FROM "+table+" WHERE embedding_config_id=? LIMIT ?)", target, cleanupBatch)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected > 0 {
				return nil
			}
			if target == 0 && table == "cognitive_memory_version_vectors" {
				result = tx.Exec(`UPDATE cognitive_memories SET impression_embedding=X'' WHERE id IN (
					SELECT id FROM cognitive_memories WHERE length(impression_embedding)>0 LIMIT ?)`, cleanupBatch)
				if result.Error != nil || result.RowsAffected > 0 {
					return result.Error
				}
			}
			return tx.Model(&t).Update("cleanup_main_index", t.CleanupMainIndex+1).Error
		})
	}
	if t.CleanupKBCursorID < t.CleanupKBUpperID {
		var next int64
		if err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Raw(`SELECT COALESCE(MIN(id),0) FROM (SELECT id FROM knowledge_bases UNION
				SELECT kb_id FROM embedding_rebuild_items WHERE task_id=?) WHERE id>? AND id<=?`,
				t.ID, t.CleanupKBCursorID, t.CleanupKBUpperID).Scan(&next).Error; err != nil {
				return err
			}
			if next == 0 {
				return tx.Model(&t).Update("cleanup_kb_cursor_id", t.CleanupKBUpperID).Error
			}
			return nil
		}); err != nil {
			return err
		}
		if next == 0 {
			return nil
		}
		if err := kb.Clean(ctx, next, target); err != nil {
			gone, lookup := deletedKB(db, t.ID, next)
			if !gone || lookup != nil {
				return errors.Join(err, lookup)
			}
		}
		return db.Model(&t).Update("cleanup_kb_cursor_id", next).Error
	}
	cleared := false
	err := db.Transaction(func(tx *gorm.DB) error {
		result := tx.Exec("DELETE FROM embedding_rebuild_items WHERE id IN (SELECT id FROM embedding_rebuild_items WHERE task_id=? LIMIT ?)", t.ID, cleanupBatch)
		if result.Error != nil || result.RowsAffected > 0 {
			return result.Error
		}
		if err := tx.Where("task_id=?", t.ID).Delete(&model.EmbeddingRebuildScan{}).Error; err != nil {
			return err
		}
		terminal := model.EmbeddingDone
		if t.Phase == model.EmbeddingCancelling {
			terminal = model.EmbeddingCancelled
		}
		if err := tx.Model(&t).Update("phase", terminal).Error; err != nil {
			return err
		}
		result = tx.Model(&model.EmbeddingSettings{}).Where("id=1 AND active_switch_task_id=?", t.ID).Update("active_switch_task_id", 0)
		cleared = result.RowsAffected != 0
		return result.Error
	})
	if err == nil && cleared {
		notifySwitchStatus()
	}
	return err
}

// Run owns candidate dispatch and publication for the life of the server.
// A nil publisher disables client notifications for callers that only run the switch.
func Run(ctx context.Context, kb KBStorage, publisher notification.Publisher) {
	if publisher != nil {
		notificationCtx, cancelNotifications := context.WithCancel(ctx)
		notificationsDone := make(chan struct{})
		go func() {
			defer close(notificationsDone)
			runSwitchNotifications(notificationCtx, publisher)
		}()
		defer func() {
			cancelNotifications()
			<-notificationsDone
		}()
	}
	if settings, _, err := currentTask(database.DB.WithContext(ctx)); err == nil && settings.ServingConfigID() != 0 {
		kb.RequestHNSWBuild(settings.ActiveConfigID)
	}
	for ctx.Err() == nil {
		_, t, err := currentTask(database.DB.WithContext(ctx))
		if err == nil {
			switch t.Phase {
			case model.EmbeddingBuilding:
				var more, worked bool
				more, err = scan(ctx, t)
				if err == nil {
					worked, err = work(ctx, t, kb)
				}
				if err == nil && (more || worked) {
					continue
				}
				if err == nil {
					err = publish(ctx, t, kb)
				}
			case model.EmbeddingCleaning, model.EmbeddingCancelling:
				if t.Error.Status == 0 && t.Error.Message == "" {
					err = clean(ctx, t, kb)
					if err == nil {
						continue
					}
				}
			}
		}
		if err != nil && ctx.Err() == nil {
			applogger.Error("Embedding switch step", "task_id", t.ID, "error", err)
			if t.ID != 0 {
				if saveErr := setTaskError(database.DB.WithContext(ctx), t, 0, err); saveErr != nil {
					applogger.Error("Save embedding switch error", "task_id", t.ID, "error", saveErr)
				} else {
					notifySwitchStatus()
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-time.After(taskPoll):
		}
	}
}

type Status = model.EmbeddingSwitchStatus

// GetStatus exposes progress without exposing coordinator internals.
func GetStatus(ctx context.Context) (Status, error) {
	var out Status
	err := database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		s, t, err := currentTask(tx)
		if err != nil {
			return err
		}
		out.ActiveConfigID = s.ServingConfigID()
		out.LegacyServing = s.ActiveConfigID == 0 && s.LegacyConfigID != 0
		if t.ID == 0 {
			return nil
		}
		out.TaskID = t.ID
		out.TargetConfigID = t.TargetConfigID
		out.Phase = t.Phase
		out.ErrorStatus = t.Error.Status
		out.ErrorMessage = t.Error.Message
		if len(t.Error.Body) > 0 {
			out.ErrorMessage = string(t.Error.Body)
		}
		var incomplete int64
		if err = tx.Model(&model.EmbeddingRebuildScan{}).Where("task_id=? AND cursor_id<upper_id", t.ID).Count(&incomplete).Error; err != nil {
			return err
		}
		out.Enumerating = incomplete > 0
		items := tx.Model(&model.EmbeddingRebuildItem{}).Where("task_id=? AND source_kind<>?", t.ID, model.EmbeddingKBDeleted)
		if err = items.Session(&gorm.Session{}).Count(&out.Total).Error; err != nil {
			return err
		}
		return items.Where("state=?", model.EmbeddingItemDone).Count(&out.Completed).Error
	})
	return out, err
}

func InvalidID() error { return fmt.Errorf("%w: configuration ID must be positive", ErrInvalidConfig) }
