package kb

import (
	"bufio"
	"database/sql"
	"fmt"
	"math"
	"os"
	"slices"
	"sort"
	"sync"

	"qingqiu-world-server/internal/database"
	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/embedding"
	"qingqiu-world-server/internal/service/kb/paths"
	"qingqiu-world-server/internal/service/vectorutils"
	"qingqiu-world-server/pkg/hnsw"

	_ "github.com/glebarez/go-sqlite/compat"
	"gorm.io/gorm"
)

// pendingVector holds a vector awaiting insertion into the HNSW graph
// during a flat→HNSW switch.
type pendingVector struct {
	ChunkID   uint64
	Embedding []float32
}

// indexManager manages the vector index for a single knowledge base.
// It supports both Flat (brute-force) and HNSW indexing modes,
// with automatic switching based on vector count threshold.
//
// The database connection is obtained from the database package directly.
type indexManager struct {
	configID      int64
	closing       bool
	builders      sync.WaitGroup
	mu            sync.RWMutex
	graph         *hnsw.SavedGraph[uint64]
	indexType     model.KnowledgeBaseIndexType
	indexPath     string
	vectorsDBPath string
	vectorsDB     *sql.DB
	kbID          int64
	threshold     int
	pendingAdds   []pendingVector
	loaded        bool
}

// newIndexManager creates an indexManager for a knowledge base.
func newIndexManager(kind model.KnowledgeBaseIndexType, indexFilePath, vectorsDBPath string, kbID int64, threshold int) *indexManager {
	return &indexManager{
		indexType:     kind,
		indexPath:     indexFilePath,
		vectorsDBPath: vectorsDBPath,
		kbID:          kbID,
		threshold:     threshold,
	}
}

// Load initializes the index manager by opening the vectors database
// and loading the HNSW graph if index type is hnsw.
func (m *indexManager) Load() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.loaded {
		return nil
	}

	store, err := openExistingVectors(m.vectorsDBPath, m.configID)
	if err != nil {
		return fmt.Errorf("failed to open vectors db: %w", err)
	}
	m.vectorsDB = store.db

	if m.indexType == model.KnowledgeBaseIndexTypeHNSW {
		if err := m.loadHNSWGraph(); err != nil {
			applogger.Error("Failed to load HNSW graph, falling back to flat", "kb_id", m.kbID, "error", err)
			m.indexType = model.KnowledgeBaseIndexTypeFlat
			if result := m.indexStateQuery().Where("index_file_path = ? AND index_type = ?", m.graphLocation(), model.KnowledgeBaseIndexTypeHNSW).Update("index_type", model.KnowledgeBaseIndexTypeFlat); result.Error != nil {
				applogger.Error("failed to persist HNSW fallback to flat", "kb_id", m.kbID, "error", result.Error)
			}
		}
	}

	m.loaded = true
	return nil
}

// Close releases all resources held by the index manager.
func (m *indexManager) Close() {
	m.mu.Lock()
	m.closing = true
	m.mu.Unlock()
	m.builders.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.vectorsDB != nil {
		m.vectorsDB.Close()
		m.vectorsDB = nil
	}
	m.graph = nil
	m.loaded = false
}

// GetVector retrieves the embedding for a chunk from the vectors database.
func (m *indexManager) GetVector(chunkID int64) ([]float32, error) {
	var blob []byte
	err := m.vectorsDB.QueryRow("SELECT embedding FROM vectors WHERE chunk_id = ? AND embedding_config_id=?", chunkID, m.configID).Scan(&blob)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return vectorutils.BlobToFloat32Slice(blob), nil
}

// Add inserts a vector into the index. It writes to SQLite for persistence
// and adds to the HNSW graph if in HNSW mode. Triggers flat→HNSW switch
// when vector count exceeds threshold.
func (m *indexManager) Add(chunkID uint64, embedding []float32) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.loaded || m.closing {
		return fmt.Errorf("index manager not loaded")
	}

	blob := vectorutils.Float32SliceToBlob(embedding)
	_, err := m.vectorsDB.Exec(
		"INSERT OR REPLACE INTO vectors (embedding_config_id, chunk_id, embedding) VALUES (?, ?, ?)",
		m.configID, chunkID, blob,
	)
	if err != nil {
		return fmt.Errorf("failed to insert vector: %w", err)
	}

	m.addToMemoryIndex(chunkID, embedding)
	return nil
}

// AddToIndex adds a vector to the in-memory index only (skip SQLite write).
// Used when the vector has already been persisted by vectorStore.
func (m *indexManager) AddToIndex(chunkID uint64, embedding []float32) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.loaded || m.closing {
		return fmt.Errorf("index manager not loaded")
	}

	m.addToMemoryIndex(chunkID, embedding)
	return nil
}

// addToMemoryIndex updates the in-memory index state (HNSW graph or pending queue).
// Must be called with m.mu held.
func (m *indexManager) addToMemoryIndex(chunkID uint64, embedding []float32) {
	switch m.indexType {
	case model.KnowledgeBaseIndexTypeFlat:
		m.checkFlatToHNSW()
	case model.KnowledgeBaseIndexTypeSwitching:
		m.pendingAdds = append(m.pendingAdds, pendingVector{ChunkID: chunkID, Embedding: embedding})
	case model.KnowledgeBaseIndexTypeHNSW:
		if m.graph != nil {
			if err := safeAddToGraph(m.graph, chunkID, embedding); err != nil {
				applogger.Error("Failed to add node to HNSW graph",
					"kb_id", m.kbID, "chunk_id", chunkID, "error", err)
			}
		}
	}
}

// checkFlatToHNSW checks if vector count exceeds threshold and triggers HNSW switch.
func (m *indexManager) checkFlatToHNSW() {
	var count int
	m.vectorsDB.QueryRow("SELECT COUNT(*) FROM vectors WHERE embedding_config_id=?", m.configID).Scan(&count)

	if count >= m.threshold {
		location := m.graphLocation()
		query := m.indexStateQuery().Where("(index_file_path <> ? OR index_type = ?)", location, model.KnowledgeBaseIndexTypeFlat)
		result := query.Updates(map[string]any{"index_type": model.KnowledgeBaseIndexTypeSwitching, "index_file_path": location})
		if result.RowsAffected == 1 {
			m.indexType = model.KnowledgeBaseIndexTypeSwitching
			m.builders.Add(1)
			go func() { defer m.builders.Done(); m.buildHNSWIndex() }()
		}
	}
}

// buildHNSWIndex builds the HNSW graph from all vectors in SQLite.
// Runs asynchronously. During build, new vectors go to pendingAdds queue.
// The graph is not assigned to m.graph until fully built (including pending
// vectors), because hnsw.Graph is not concurrency-safe.
func (m *indexManager) buildHNSWIndex() {
	defer func() {
		if r := recover(); r != nil {
			applogger.Error("HNSW build panic", "kb_id", m.kbID, "panic", r)
			m.casIndexType(model.KnowledgeBaseIndexTypeSwitching, model.KnowledgeBaseIndexTypeFlat)
		}
	}()

	applogger.Info("Building HNSW index", "kb_id", m.kbID)

	if m.vectorsDB == nil {
		applogger.Error("HNSW build: vectorsDB not initialized", "kb_id", m.kbID)
		m.casIndexType(model.KnowledgeBaseIndexTypeSwitching, model.KnowledgeBaseIndexTypeFlat)
		return
	}

	entries, err := m.loadAllVectors()
	if err != nil {
		applogger.Error("Failed to load vectors for HNSW build", "kb_id", m.kbID, "error", err)
		m.casIndexType(model.KnowledgeBaseIndexTypeSwitching, model.KnowledgeBaseIndexTypeFlat)
		return
	}
	applogger.Info("HNSW build: vectors loaded", "kb_id", m.kbID, "count", len(entries))

	dimStats := m.analyzeEmbeddings(entries)
	applogger.Info("HNSW build: embedding stats",
		"kb_id", m.kbID, "expected_dim", m.threshold,
		"min_dim", dimStats.minDim, "max_dim", dimStats.maxDim,
		"zero_count", dimStats.zeroCount, "nan_count", dimStats.nanCount)

	if dimStats.nanCount > 0 {
		applogger.Error("HNSW build: found NaN/Inf in embeddings, aborting", "kb_id", m.kbID, "count", dimStats.nanCount)
		m.casIndexType(model.KnowledgeBaseIndexTypeSwitching, model.KnowledgeBaseIndexTypeFlat)
		return
	}
	if dimStats.minDim != dimStats.maxDim {
		applogger.Error("HNSW build: inconsistent embedding dimensions",
			"kb_id", m.kbID, "min_dim", dimStats.minDim, "max_dim", dimStats.maxDim)
		m.casIndexType(model.KnowledgeBaseIndexTypeSwitching, model.KnowledgeBaseIndexTypeFlat)
		return
	}

	sg := &hnsw.SavedGraph[uint64]{Graph: hnsw.NewGraph[uint64](), Path: m.indexPath}

	addedChunkIDs := make(map[uint64]bool)

	for i, e := range entries {
		if !isValidEmbedding(e.Embedding) {
			applogger.Error("HNSW build: invalid embedding",
				"kb_id", m.kbID, "index", i, "total", len(entries),
				"chunk_id", e.ChunkID, "embedding_len", len(e.Embedding))
			m.casIndexType(model.KnowledgeBaseIndexTypeSwitching, model.KnowledgeBaseIndexTypeFlat)
			return
		}
		if err := safeAddToGraph(sg, uint64(e.ChunkID), e.Embedding); err != nil {
			sample := sampleEmbedding(e.Embedding)
			applogger.Error("HNSW build: failed to add node",
				"kb_id", m.kbID, "index", i, "total", len(entries),
				"chunk_id", e.ChunkID, "embedding_len", len(e.Embedding),
				"sample", sample, "error", err)
			m.casIndexType(model.KnowledgeBaseIndexTypeSwitching, model.KnowledgeBaseIndexTypeFlat)
			return
		}
		addedChunkIDs[uint64(e.ChunkID)] = true
		if (i+1)%100 == 0 {
			applogger.Info("HNSW build: progress", "kb_id", m.kbID, "added", i+1, "total", len(entries))
		}
	}

	// Writes that land while the graph is being saved remain queued. Keep
	// serving Flat until all of them have reached the saved candidate.
	for {
		m.mu.Lock()
		pending := m.pendingAdds
		m.pendingAdds = nil
		closing := m.closing
		m.mu.Unlock()
		if closing {
			return
		}

		for _, entry := range pending {
			if old, exists := sg.Lookup(entry.ChunkID); exists && slices.Equal(old, entry.Embedding) {
				continue
			}
			if err := safeAddToGraph(sg, entry.ChunkID, entry.Embedding); err != nil {
				applogger.Error("Failed to include a pending KB vector", "kb_id", m.kbID, "chunk_id", entry.ChunkID, "error", err)
				m.casIndexType(model.KnowledgeBaseIndexTypeSwitching, model.KnowledgeBaseIndexTypeFlat)
				return
			}
			addedChunkIDs[entry.ChunkID] = true
		}
		if err := saveGraph(sg); err != nil {
			applogger.Error("Failed to save HNSW graph", "kb_id", m.kbID, "error", err)
			m.casIndexType(model.KnowledgeBaseIndexTypeSwitching, model.KnowledgeBaseIndexTypeFlat)
			return
		}
		m.mu.Lock()
		if m.closing {
			m.mu.Unlock()
			return
		}
		if len(m.pendingAdds) == 0 {
			m.graph = sg
			m.indexType = model.KnowledgeBaseIndexTypeHNSW
			m.mu.Unlock()
			break
		}
		m.mu.Unlock()
	}

	if err := m.indexStateQuery().Where("index_file_path = ? AND index_type = ?", m.graphLocation(), model.KnowledgeBaseIndexTypeSwitching).
		Update("index_type", model.KnowledgeBaseIndexTypeHNSW).Error; err != nil {
		applogger.Error("failed to update KB index type after HNSW build", "kb_id", m.kbID, "error", err)
	}

	applogger.Info("HNSW index built successfully", "kb_id", m.kbID,
		"total_vectors", len(addedChunkIDs))
}

// Search performs a vector similarity search.
func (m *indexManager) Search(query []float32, topK int) ([]searchCandidate, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if !m.loaded || m.closing {
		return nil, fmt.Errorf("index manager not loaded")
	}

	switch m.indexType {
	case model.KnowledgeBaseIndexTypeHNSW:
		return m.searchHNSW(query, topK)
	case model.KnowledgeBaseIndexTypeSwitching, model.KnowledgeBaseIndexTypeFlat:
		return m.searchFlat(query, topK)
	default:
		return nil, fmt.Errorf("unknown index type: %d", m.indexType)
	}
}

func (m *indexManager) searchHNSW(query []float32, topK int) ([]searchCandidate, error) {
	if m.graph == nil {
		return m.searchFlat(query, topK)
	}
	if dims := m.graph.Dims(); dims != 0 && dims != len(query) {
		return m.searchFlat(query, topK)
	}

	neighbors := m.graph.Search(query, topK)
	if len(neighbors) == 0 {
		return nil, nil
	}

	results := make([]searchCandidate, 0, len(neighbors))
	for _, n := range neighbors {
		var blob []byte
		err := m.vectorsDB.QueryRow(
			"SELECT embedding FROM vectors WHERE chunk_id = ? AND embedding_config_id=?", n.Key, m.configID,
		).Scan(&blob)
		if err != nil {
			applogger.Error("failed to scan vector embedding in index manager", "chunk_id", n.Key, "error", err)
			continue
		}
		vec := vectorutils.BlobToFloat32Slice(blob)
		if len(vec) != len(query) {
			continue
		}
		results = append(results, searchCandidate{
			ChunkID: n.Key,
			Score:   vectorutils.CosineSimilarity(query, vec),
		})
	}

	return results, nil
}

func (m *indexManager) searchFlat(query []float32, topK int) ([]searchCandidate, error) {
	entries, err := m.loadAllVectors()
	if err != nil {
		return nil, err
	}

	type scored struct {
		chunkID uint64
		score   float64
	}

	scores := make([]scored, 0, len(entries))
	for _, e := range entries {
		if len(e.Embedding) != len(query) {
			continue
		}
		sim := vectorutils.CosineSimilarity(query, e.Embedding)
		scores = append(scores, scored{chunkID: uint64(e.ChunkID), score: sim})
	}
	if len(entries) != 0 && len(scores) == 0 {
		return nil, fmt.Errorf("no KB vectors match the query dimension %d", len(query))
	}

	sort.Slice(scores, func(i, j int) bool {
		return scores[i].score > scores[j].score
	})

	if topK > len(scores) {
		topK = len(scores)
	}

	results := make([]searchCandidate, topK)
	for i := 0; i < topK; i++ {
		results[i] = searchCandidate{
			ChunkID: scores[i].chunkID,
			Score:   scores[i].score,
		}
	}
	return results, nil
}

func (m *indexManager) loadAllVectors() ([]vectorEntry, error) {
	rows, err := m.vectorsDB.Query("SELECT chunk_id, embedding FROM vectors WHERE embedding_config_id=?", m.configID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []vectorEntry
	for rows.Next() {
		var chunkID int64
		var blob []byte
		if err := rows.Scan(&chunkID, &blob); err != nil {
			return nil, err
		}
		entries = append(entries, vectorEntry{
			ChunkID:   chunkID,
			Embedding: vectorutils.BlobToFloat32Slice(blob),
		})
	}
	return entries, rows.Err()
}

func (m *indexManager) loadHNSWGraph() error {
	file, err := os.Open(m.indexPath)
	if err != nil {
		return err
	}
	defer file.Close()
	graph := hnsw.NewGraph[uint64]()
	if err = graph.Import(bufio.NewReader(file)); err != nil {
		return err
	}
	// Incremental updates may not have been written to the saved graph before
	// restart. Keep using the authoritative vectors if the saved graph is stale.
	rows, err := m.vectorsDB.Query("SELECT chunk_id,embedding FROM vectors WHERE embedding_config_id=?", m.configID)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var id uint64
		var stored []byte
		if err = rows.Scan(&id, &stored); err != nil {
			return err
		}
		vector, ok := graph.Lookup(id)
		if !ok || !slices.Equal(vector, vectorutils.BlobToFloat32Slice(stored)) {
			return fmt.Errorf("saved graph does not contain current chunk %d", id)
		}
		count++
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if graph.Len() != count {
		return fmt.Errorf("saved graph has %d nodes for %d vectors", graph.Len(), count)
	}
	m.graph = &hnsw.SavedGraph[uint64]{Graph: graph, Path: m.indexPath}
	return nil
}

func (m *indexManager) casIndexType(from, to model.KnowledgeBaseIndexType) bool {
	result := m.indexStateQuery().Where("index_file_path = ? AND index_type = ?", m.graphLocation(), from).
		Update("index_type", to)
	if result.RowsAffected == 1 {
		m.mu.Lock()
		m.indexType = to
		m.mu.Unlock()
		return true
	}
	return false
}

func (m *indexManager) graphLocation() string {
	return paths.Graph(m.kbID, m.configID)
}

// isValidEmbedding checks if an embedding vector is valid for HNSW insertion.
// Returns false if the embedding is nil, empty, or contains NaN/Inf values.
func isValidEmbedding(emb []float32) bool {
	if len(emb) == 0 {
		return false
	}
	for _, v := range emb {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return false
		}
	}
	return true
}

// embeddingStats holds statistics about a batch of embeddings.
type embeddingStats struct {
	minDim    int
	maxDim    int
	zeroCount int
	nanCount  int
}

// analyzeEmbeddings analyzes a batch of embeddings for diagnostic purposes.
func (m *indexManager) analyzeEmbeddings(entries []vectorEntry) embeddingStats {
	stats := embeddingStats{
		minDim:    -1,
		maxDim:    0,
		zeroCount: 0,
		nanCount:  0,
	}
	for _, e := range entries {
		dim := len(e.Embedding)
		if stats.minDim < 0 || dim < stats.minDim {
			stats.minDim = dim
		}
		if dim > stats.maxDim {
			stats.maxDim = dim
		}

		isZero := true
		for _, v := range e.Embedding {
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				stats.nanCount++
				break
			}
			if v != 0 {
				isZero = false
			}
		}
		if isZero && dim > 0 {
			stats.zeroCount++
		}
	}
	return stats
}

// sampleEmbedding returns a sample of the embedding for logging (first 5 values).
func sampleEmbedding(emb []float32) []float32 {
	if len(emb) <= 5 {
		return emb
	}
	return emb[:5]
}

// safeAddToGraph safely adds a node to the HNSW graph, recovering from panics.
func safeAddToGraph(sg *hnsw.SavedGraph[uint64], chunkID uint64, embedding []float32) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic adding chunk %d: %v", chunkID, r)
		}
	}()
	if _, exists := sg.Lookup(chunkID); exists {
		sg.Delete(chunkID)
	}
	sg.Add(hnsw.MakeNode(chunkID, embedding))
	return nil
}

// searchCandidate represents a candidate result from index search.
type searchCandidate struct {
	ChunkID uint64
	Score   float64
}

// saveGraph persists the HNSW graph to disk atomically.
// Writes to a temp file first, then renames to the target path.
// os.Rename replaces the target atomically on POSIX and has worked
// on Windows since Go 1.15.
func saveGraph(sg *hnsw.SavedGraph[uint64]) error {
	tmpPath := sg.Path + ".tmp"
	f, err := os.Create(tmpPath)
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}

	wr := bufio.NewWriter(f)
	if err := sg.Export(wr); err != nil {
		f.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("export: %w", err)
	}
	if err := wr.Flush(); err != nil {
		f.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("flush: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("close: %w", err)
	}
	if err := os.Rename(tmpPath, sg.Path); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("rename: %w", err)
	}
	return nil
}

// indexStateQuery prevents a retiring manager from changing the active configuration's mode.
func (m *indexManager) indexStateQuery() *gorm.DB {
	db := database.DB.Model(&model.KnowledgeBase{}).Where("id=?", m.kbID)
	if m.configID != 0 || embedding.Managed() {
		db = db.Where("EXISTS (SELECT 1 FROM embedding_settings WHERE id=1 AND active_config_id=?)", m.configID)
	}
	return db
}
