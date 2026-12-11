package embedding_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/dops"
	"qingqiu-world-server/internal/migration/dev/unreleased"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/embedding"
	"qingqiu-world-server/internal/service/kb"
	"qingqiu-world-server/internal/service/kb/paths"
)

func TestMigrationPreservesKBGrantAndFirstActivationReplacesLegacyVectors(t *testing.T) {
	root := filepath.Join(t.TempDir(), "KB 资料 #100%")
	t.Setenv("DATA_ROOT", root)
	config.Init()
	db := openRecoveryDB(t)
	requireRecovery(t, database.InitializeFreshAt(db, "0.1.21"))
	ctx := context.Background()
	var calls atomic.Int64
	provider := recoveryProvider(t, &calls)
	stamp := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	const configID = 11
	const namedConfigID = 12
	const namedConfigName = "Released custom name"
	const insertConfig = `INSERT INTO embedding_configs (id, name, model_id, base_url, api_key, description, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?)`
	requireRecovery(t, db.Exec(insertConfig, configID, "", "a", provider.URL, "fixture-key", "", stamp, stamp).Error)
	requireRecovery(t, db.Exec(insertConfig, namedConfigID, namedConfigName, "b", provider.URL, "fixture-key", "", stamp, stamp).Error)
	book := model.KnowledgeBase{ID: 17, Name: "Released KB", CreatedAt: stamp, UpdatedAt: stamp}
	requireRecovery(t, db.Create(&book).Error)
	persons := []model.Person{
		{ID: 42, Name: "Granted", Type: model.PersonTypeAI},
		{ID: 43, Name: "Without grant", Type: model.PersonTypeAI},
	}
	requireRecovery(t, db.Create(&persons).Error)
	grant := model.KBAccess{ID: 25, PersonID: persons[0].ID, KBID: book.ID, CreatedAt: stamp, UpdatedAt: stamp}
	requireRecovery(t, db.Create(&grant).Error)
	previousRoot := t.TempDir()
	uploadName := "original #.txt"
	const nameWithBackslash = `original #\notes.txt`
	if _, err := filepath.Localize(nameWithBackslash); err == nil {
		uploadName = nameWithBackslash
	}
	uploadLocation := paths.Upload(book.ID, uploadName)
	nativeUpload := filepath.FromSlash(uploadLocation)
	retiredLocation := paths.Upload(book.ID, "retired.txt")
	doc := model.Document{ID: 71, KnowledgeBaseID: book.ID, Title: "Released document", Status: model.DocumentStatusReady,
		FilePath:         filepath.Join(previousRoot, nativeUpload),
		ActiveRevisionID: 1, CreatedAt: stamp, UpdatedAt: stamp}
	requireRecovery(t, db.Create(&doc).Error)
	revision := model.DocumentRevision{ID: 1, DocumentID: doc.ID, CanonicalFingerprint: "released-source",
		BlobPath: filepath.Join("..", "data", nativeUpload), CreatedAt: stamp, UpdatedAt: stamp}
	requireRecovery(t, db.Create(&revision).Error)
	orphan := model.DocumentRevision{ID: 2, DocumentID: 99, CanonicalFingerprint: "retired-source",
		BlobPath: filepath.Join(previousRoot, filepath.FromSlash(retiredLocation)), CreatedAt: stamp, UpdatedAt: stamp}
	requireRecovery(t, db.Create(&orphan).Error)
	chunk := model.DocumentChunk{ID: 83, DocumentID: doc.ID, KnowledgeBaseID: book.ID, RevisionID: 1, SearchText: "legacy content", CreatedAt: stamp}
	requireRecovery(t, db.Create(&chunk).Error)
	daily := model.DailyMemory{PersonID: persons[0].ID, LocalDate: "2026-01-02", Summary: "legacy daily",
		Embedding: []byte{0, 0, 128, 63, 0, 0, 0, 0}}
	requireRecovery(t, db.Create(&daily).Error)
	memory := model.CognitiveMemory{PersonID: persons[0].ID, Description: "legacy concern",
		Embedding: daily.Embedding, ImpressionEmbedding: daily.Embedding}
	requireRecovery(t, db.Create(&memory).Error)
	version := model.CognitiveMemoryVersion{MemoryID: memory.ID, Revision: 1, ProcessID: 1, Impression: "current legacy impression"}
	requireRecovery(t, db.Create(&version).Error)

	folder := filepath.Join(root, "kb", strconv.FormatInt(book.ID, 10))
	destination := filepath.Join(root, nativeUpload)
	requireRecovery(t, os.MkdirAll(filepath.Dir(destination), 0700))
	requireRecovery(t, os.WriteFile(destination, []byte("legacy document source"), 0600))
	local, err := sql.Open("sqlite3", filepath.Join(folder, "vectors.db"))
	requireRecovery(t, err)
	_, err = local.Exec(`CREATE TABLE vectors (id INTEGER PRIMARY KEY, chunk_id INTEGER UNIQUE,
		embedding BLOB NOT NULL, created_at TIMESTAMP)`)
	requireRecovery(t, err)
	_, err = local.Exec("INSERT INTO vectors VALUES (?,?,?,?)", 37, chunk.ID, daily.Embedding, stamp)
	requireRecovery(t, err)
	requireRecovery(t, local.Close())

	requireRecovery(t, db.Exec("UPDATE knowledge_bases SET index_file_path=? WHERE id=?",
		filepath.Join(previousRoot, filepath.FromSlash(paths.Graph(book.ID, 0))), book.ID).Error)
	requireRecovery(t, unreleased.Apply(db, 5, root))
	draft := model.EmbeddingConfig{Name: "\t\u3000", ModelID: "draft-model", CreatedAt: stamp, UpdatedAt: stamp}
	requireRecovery(t, db.Create(&draft).Error)
	requireRecovery(t, unreleased.Apply(db, 6, root))
	requireRecovery(t, unreleased.Apply(db, 6, root))
	requireRecovery(t, unreleased.Apply(db, 7, root))
	requireRecovery(t, unreleased.Apply(db, 7, root))
	// Step 5 replays against current models. Remove the new column to exercise
	// step 8 against the schema of a development database already at step 7.
	requireRecovery(t, db.Exec("ALTER TABLE embedding_configs DROP COLUMN batch_size").Error)
	requireRecovery(t, unreleased.Apply(db, 8, root))
	requireRecovery(t, unreleased.Apply(db, 8, root))
	requireRecovery(t, db.First(&doc, doc.ID).Error)
	requireRecovery(t, db.First(&revision, revision.ID).Error)
	requireRecovery(t, db.First(&orphan, orphan.ID).Error)
	requireRecovery(t, db.First(&book, book.ID).Error)
	if doc.FilePath != uploadLocation || revision.BlobPath != uploadLocation || orphan.BlobPath != retiredLocation ||
		book.IndexFilePath != paths.Graph(book.ID, 0) {
		t.Fatal("upgrade did not make KB file locations relative to the data root")
	}
	if !doc.UpdatedAt.Equal(stamp) || !revision.UpdatedAt.Equal(stamp) || !orphan.UpdatedAt.Equal(stamp) || !book.UpdatedAt.Equal(stamp) {
		t.Fatal("path migration modified timestamps")
	}
	upload, err := kb.ResolveDocumentSource(doc)
	requireRecovery(t, err)
	contents, err := os.ReadFile(upload)
	requireRecovery(t, err)
	if upload != destination || string(contents) != "legacy document source" {
		t.Fatal("migrated upload did not resolve against the relocated root")
	}
	requireRecovery(t, embedding.Restore())
	serving, err := embedding.GetStatus(ctx)
	requireRecovery(t, err)
	if serving.ActiveConfigID != configID || !serving.LegacyServing || embedding.ActiveConfigID() != 0 || !embedding.Available() {
		t.Fatalf("upgrade did not restore the legacy connection in namespace zero: %+v", serving)
	}
	var saved model.EmbeddingConfig
	requireRecovery(t, db.First(&saved, configID).Error)
	if calls.Load() != 0 || saved.EmbeddingDimension != 0 || !saved.Frozen || !saved.UpdatedAt.Equal(stamp) || saved.Name != saved.ModelID {
		t.Fatal("migration did not backfill the serving configuration name while preserving its probe state and timestamp")
	}
	var named model.EmbeddingConfig
	requireRecovery(t, db.First(&named, namedConfigID).Error)
	if named.Name != namedConfigName || !named.UpdatedAt.Equal(stamp) {
		t.Fatal("migration changed an existing custom configuration name or timestamp")
	}
	requireRecovery(t, db.First(&draft, draft.ID).Error)
	if draft.Name != draft.ModelID || !draft.UpdatedAt.Equal(stamp) {
		t.Fatal("migration did not backfill the whitespace-only draft name while preserving its timestamp")
	}
	if saved.BatchSize != 1 || named.BatchSize != 1 || draft.BatchSize != 1 {
		t.Fatal("migration did not apply the default batch size to existing configurations")
	}
	if err := embedding.DeleteConfiguration(ctx, configID); !errors.Is(err, embedding.ErrConflict) {
		t.Fatalf("deletion did not protect the serving legacy config: %v", err)
	}
	legacy, release, err := embedding.Begin(ctx)
	requireRecovery(t, err)
	impressions, err := embedding.CurrentImpressions(legacy, db, []int64{memory.ID})
	requireRecovery(t, err)
	if !bytes.Equal(impressions[memory.ID], memory.ImpressionEmbedding) {
		t.Fatal("legacy impression vector was unavailable")
	}
	_, err = embedding.UpdateBatchSize(ctx, configID, 2)
	requireRecovery(t, err)
	vectors, err := embedding.Embed(legacy, []string{"before first activation", "another legacy input"}, nil)
	release()
	requireRecovery(t, err)
	if len(vectors) != 2 || len(vectors[0]) != 2 || vectors[0][0] != 1 || calls.Load() != 1 {
		t.Fatalf("legacy operation did not batch both inputs with the previous provider: vectors=%v calls=%d", vectors, calls.Load())
	}
	_, err = embedding.UpdateBatchSize(ctx, configID, 1)
	requireRecovery(t, err)

	checkAccess := func() {
		t.Helper()
		var preserved model.KBAccess
		requireRecovery(t, db.First(&preserved, grant.ID).Error)
		if preserved.KBID != grant.KBID || preserved.PersonID != grant.PersonID ||
			!preserved.CreatedAt.Equal(stamp) || !preserved.UpdatedAt.Equal(stamp) {
			t.Fatalf("legacy grant changed: %+v", preserved)
		}
		allowed, err := dops.ListGrantedPersons(book.ID)
		requireRecovery(t, err)
		if len(allowed) != 1 || allowed[0].ID != persons[0].ID {
			t.Fatal("migration or activation changed effective KB access")
		}
	}
	checkAccess()
	ownLegacy := func(table string) int64 {
		t.Helper()
		var count int64
		requireRecovery(t, db.Table(table).Where("embedding_config_id=0").Count(&count).Error)
		return count
	}
	if ownLegacy("daily_memory_vectors") != 1 {
		t.Fatal("migration did not isolate the legacy daily vector")
	}
	vectorDB, err := sql.Open("sqlite3", filepath.Join(folder, "vectors.db"))
	requireRecovery(t, err)
	defer vectorDB.Close()
	var vectorID, count int64
	var storedStamp time.Time
	requireRecovery(t, vectorDB.QueryRow("SELECT id, created_at FROM vectors WHERE chunk_id=? AND embedding_config_id=0", chunk.ID).Scan(&vectorID, &storedStamp))
	if vectorID != 37 || !storedStamp.Equal(stamp) {
		t.Fatal("migration lost the legacy KB vector identity or timestamp")
	}

	candidate, err := embedding.ProbeConfiguration(ctx, configID)
	requireRecovery(t, err)
	requireRecovery(t, embedding.Restore())
	if embedding.ActiveConfigID() != 0 {
		t.Fatal("probing the legacy connection published its vectors after restart")
	}
	beforeRebuild := calls.Load()
	runCtx := startRecoveryCoordinator(t, interruptedStorage{})
	task, err := embedding.Activate(runCtx, candidate.ID)
	requireRecovery(t, err)
	if task.ID == 0 || task.FromConfigID != 0 {
		t.Fatalf("explicit rebuild of the legacy configuration was not accepted: %+v", task)
	}
	waitRecoveryStatus(t, func(s embedding.Status) bool {
		return s.ActiveConfigID == candidate.ID && s.TaskID == 0 && !s.LegacyServing
	})
	requireRecovery(t, vectorDB.QueryRow("SELECT COUNT(*) FROM vectors WHERE embedding_config_id=0").Scan(&count))
	if count != 0 || ownLegacy("daily_memory_vectors") != 0 {
		t.Fatal("first activation did not clear legacy vectors")
	}
	match, err := (kb.EmbeddingStorage{}).Matches(ctx, book.ID, candidate.ID, chunk.ID, embedding.Fingerprint(chunk.SearchText), 2)
	requireRecovery(t, err)
	// With the default batch size, daily memory, cognitive description,
	// cognitive impression, and the KB chunk each use a separate request.
	if !match || calls.Load()-beforeRebuild != 4 {
		t.Fatalf("first activation did not rebuild authoritative sources: match=%v calls=%d", match, calls.Load()-beforeRebuild)
	}
	checkAccess()
}

func TestMigrationRecoversMissingKBVectorStores(t *testing.T) {
	root := t.TempDir()
	t.Setenv("DATA_ROOT", root)
	config.Init()
	db := openRecoveryDB(t)
	requireRecovery(t, database.InitializeFreshAt(db, "0.1.21"))
	var calls atomic.Int64
	provider := recoveryProvider(t, &calls)
	stamp := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	requireRecovery(t, db.Exec("INSERT INTO embedding_configs (name, base_url, model_id, api_key, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
		"Legacy connection", provider.URL, "a", "fixture-key", stamp, stamp).Error)
	empty := model.KnowledgeBase{Name: "Empty"}
	lost := model.KnowledgeBase{Name: "Missing legacy vectors", IndexType: model.KnowledgeBaseIndexTypeHNSW,
		VectorCount: 9, DeletedCount: 3}
	requireRecovery(t, db.Create(&empty).Error)
	requireRecovery(t, db.Create(&lost).Error)
	upload := paths.Upload(lost.ID, "source.txt")
	sourcePath := filepath.Join(root, filepath.FromSlash(upload))
	const source = "sample durable knowledge"
	requireRecovery(t, os.MkdirAll(filepath.Dir(sourcePath), 0700))
	requireRecovery(t, os.WriteFile(sourcePath, []byte(source), 0600))
	doc := model.Document{KnowledgeBaseID: lost.ID, Title: "Source", FilePath: sourcePath, Status: model.DocumentStatusReady}
	requireRecovery(t, db.Create(&doc).Error)
	revision := model.DocumentRevision{DocumentID: doc.ID, BlobPath: sourcePath, CanonicalFingerprint: "missing-vectors-source",
		Status: model.DocumentRevisionStatusReady, ProvenanceStatus: model.DocumentRevisionProvenanceVerified}
	requireRecovery(t, db.Create(&revision).Error)
	requireRecovery(t, db.Model(&doc).UpdateColumn("active_revision_id", revision.ID).Error)
	chunk := model.DocumentChunk{KnowledgeBaseID: lost.ID, DocumentID: doc.ID, RevisionID: revision.ID,
		Content: source, SearchText: source}
	requireRecovery(t, db.Create(&chunk).Error)
	person := model.Person{Name: "Granted Agent", Type: model.PersonTypeAI}
	requireRecovery(t, db.Create(&person).Error)
	grant := model.KBAccess{KBID: lost.ID, PersonID: person.ID}
	requireRecovery(t, db.Create(&grant).Error)

	requireRecovery(t, unreleased.Apply(db, 5, root))
	requireRecovery(t, unreleased.Apply(db, 7, root))
	for _, book := range []*model.KnowledgeBase{&empty, &lost} {
		requireRecovery(t, db.First(book, book.ID).Error)
		path := filepath.Join(root, "kb", strconv.FormatInt(book.ID, 10), "vectors.db")
		dsn, err := database.SQLiteFileURI(path, "mode=ro")
		requireRecovery(t, err)
		vectors, err := sql.Open("sqlite", dsn)
		requireRecovery(t, err)
		var total int
		requireRecovery(t, vectors.QueryRow("SELECT COUNT(embedding_config_id) FROM vectors").Scan(&total))
		requireRecovery(t, vectors.Close())
		if total != 0 || book.IndexType != model.KnowledgeBaseIndexTypeFlat || book.VectorCount != 0 {
			t.Fatalf("replacement vector store for KB %d is not empty and Flat", book.ID)
		}
	}
	if calls.Load() != 0 || empty.EmbeddingRebuildStatus != model.KnowledgeBaseEmbeddingRebuildReady ||
		lost.EmbeddingRebuildStatus != model.KnowledgeBaseEmbeddingRebuildRequired || lost.EmbeddingRebuildError == "" {
		t.Fatal("migration did not distinguish the empty KB from the KB that lost its vectors")
	}
	requireRecovery(t, db.First(&doc, doc.ID).Error)
	requireRecovery(t, db.First(&revision, revision.ID).Error)
	requireRecovery(t, db.First(&grant, grant.ID).Error)
	contents, err := os.ReadFile(sourcePath)
	requireRecovery(t, err)
	if string(contents) != source || doc.ActiveRevisionID != revision.ID || revision.BlobPath != upload ||
		grant.PersonID != person.ID || grant.KBID != lost.ID {
		t.Fatal("migration changed the source, revision, or access grant")
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	requireRecovery(t, embedding.Restore())
	requireRecovery(t, kb.Start(ctx, 1000))
	t.Cleanup(kb.Shutdown)
	hits, err := kb.SearchKB(ctx, lost.ID, "durable knowledge", 1)
	requireRecovery(t, err)
	if len(hits) != 1 || hits[0].ChunkID != chunk.ID || calls.Load() != 0 {
		t.Fatal("hybrid search did not fall back to keywords while legacy vectors were unavailable")
	}
	requireRecovery(t, db.Model(&lost).UpdateColumn("keyword_ratio", 0).Error)
	if _, err := kb.SearchKB(ctx, lost.ID, "durable knowledge", 1); err == nil || !strings.Contains(err.Error(), "requires a vector rebuild") {
		t.Fatalf("vector-only search did not report the missing legacy vectors: %v", err)
	}
	dimension := 2
	candidate, err := embedding.SaveConfiguration(ctx, 0, embedding.ConfigFields{
		Name: "Replacement", ModelID: "b", BaseURL: provider.URL, RequestedDimensions: &dimension,
	})
	requireRecovery(t, err)
	runCtx := startRecoveryCoordinator(t, kb.EmbeddingStorage{})
	_, err = embedding.Activate(runCtx, candidate.ID)
	requireRecovery(t, err)
	waitRecoveryStatus(t, func(s embedding.Status) bool {
		return s.ActiveConfigID == candidate.ID && s.TaskID == 0
	})
	requireRecovery(t, db.First(&lost, lost.ID).Error)
	if lost.EmbeddingRebuildStatus != model.KnowledgeBaseEmbeddingRebuildReady ||
		lost.EmbeddingRebuildError != "" || lost.VectorCount != 1 {
		t.Fatal("publication did not clear the recovery warning and restore the vector count")
	}
	hits, err = kb.SearchKB(ctx, lost.ID, "durable knowledge", 1)
	requireRecovery(t, err)
	if len(hits) != 1 || hits[0].ChunkID != chunk.ID {
		t.Fatal("vector search did not retrieve the original revision after publication")
	}
}

func TestMigrationPreservesAnExistingCorruptKBVectorFile(t *testing.T) {
	root := t.TempDir()
	t.Setenv("DATA_ROOT", root)
	config.Init()
	db := openRecoveryDB(t)
	requireRecovery(t, database.InitializeFreshAt(db, "0.1.21"))
	book := model.KnowledgeBase{Name: "Corrupt vector store"}
	requireRecovery(t, db.Create(&book).Error)
	path := filepath.Join(root, "kb", strconv.FormatInt(book.ID, 10), "vectors.db")
	requireRecovery(t, os.MkdirAll(filepath.Dir(path), 0700))
	const corruptFile = "not a SQLite database"
	requireRecovery(t, os.WriteFile(path, []byte(corruptFile), 0600))

	if err := unreleased.Apply(db, 5, root); err == nil {
		t.Fatal("migration treated an existing corrupt file as a missing vector database")
	}
	contents, err := os.ReadFile(path)
	requireRecovery(t, err)
	if string(contents) != corruptFile {
		t.Fatal("migration overwrote an existing corrupt vector database")
	}
}
