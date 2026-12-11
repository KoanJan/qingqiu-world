//go:build live_embedding

package kb

import (
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/embedding"
	"qingqiu-world-server/internal/service/kb/paths"
)

// TestLiveKBEmbeddingRetrieval uses two synthetic uploads and one vector query.
func TestLiveKBEmbeddingRetrieval(t *testing.T) {
	if runIsolatedKBAcceptance(t) {
		return
	}
	var missing []string
	required := func(name string) string {
		value := strings.TrimSpace(os.Getenv(name))
		if value == "" {
			missing = append(missing, name)
		}
		return value
	}
	base := required("QINGQIU_TEST_EMBEDDING_BASE_URL")
	modelID := required("QINGQIU_TEST_EMBEDDING_MODEL_ID")
	key := required("QINGQIU_TEST_EMBEDDING_API_KEY")
	size := required("QINGQIU_TEST_EMBEDDING_DIMENSION")
	if len(missing) != 0 {
		t.Fatalf("missing required environment variables: %s", strings.Join(missing, ", "))
	}
	dimension, err := strconv.Atoi(size)
	if err != nil || dimension <= 0 {
		t.Fatal("QINGQIU_TEST_EMBEDDING_DIMENSION must be a positive integer")
	}
	batchSize := 1
	if value := strings.TrimSpace(os.Getenv("QINGQIU_TEST_EMBEDDING_BATCH")); value != "" {
		batchSize, err = strconv.Atoi(value)
		if err != nil || batchSize <= 0 {
			t.Fatal("QINGQIU_TEST_EMBEDDING_BATCH must be a positive integer")
		}
	}
	endpoint, err := url.Parse(base)
	if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" || endpoint.User != nil ||
		endpoint.RawQuery != "" || endpoint.Fragment != "" {
		t.Fatal("QINGQIU_TEST_EMBEDDING_BASE_URL must be an HTTPS API base URL")
	}

	db := initializeKBAcceptance(t, 1)
	ctx := runKBAcceptanceCoordinator(t)
	configuration, err := embedding.SaveConfiguration(ctx, 0, embedding.ConfigFields{
		BaseURL: base, ModelID: modelID, Name: "Live provider", APIKey: key, RequestedDimensions: &dimension, BatchSize: &batchSize,
	})
	if err != nil || configuration.ProbeStatus != model.EmbeddingProbePassed {
		t.Fatal("live provider probe failed")
	}
	_, err = embedding.Activate(ctx, configuration.ID)
	mustKBAcceptance(t, err)
	waitKBAcceptance(t, ctx, func() bool {
		status, err := embedding.GetStatus(ctx)
		mustKBAcceptance(t, err)
		return status.ActiveConfigID == configuration.ID && status.TaskID == 0
	})
	recipe := "Oat bread recipe: mix rolled oats with warm water and bake the loaf."
	book, relevant := newAcceptanceDocument(t, db, recipe)
	other := model.Document{KnowledgeBaseID: book.ID, Title: "astronomy.txt", FileType: ".txt", Status: model.DocumentStatusPending}
	other.FilePath = paths.Upload(book.ID, other.Title)
	text := "A telescope tracks distant planets across the night sky."
	other.FileSize = int64(len(text))
	otherPath, err := ResolveDocumentSource(other)
	mustKBAcceptance(t, err)
	mustKBAcceptance(t, os.WriteFile(otherPath, []byte(text), 0600))
	mustKBAcceptance(t, db.Create(&other).Error)
	for _, doc := range []model.Document{relevant, other} {
		processDocument(ctx, book.ID, doc.ID)
		mustKBAcceptance(t, db.First(&doc, doc.ID).Error)
		if doc.Status != model.DocumentStatusReady {
			t.Fatalf("synthetic document %d did not become Ready", doc.ID)
		}
	}
	waitKBAcceptance(t, ctx, func() bool {
		mustKBAcceptance(t, db.First(&book, book.ID).Error)
		return book.IndexType == model.KnowledgeBaseIndexTypeHNSW
	})
	results, err := SearchKB(ctx, book.ID, "How do I bake bread with rolled oats?", 1)
	if err != nil {
		t.Fatal("live vector retrieval failed")
	}
	if len(results) != 1 || results[0].DocumentID != relevant.ID || !strings.Contains(results[0].Content, "rolled oats") {
		t.Fatal("vector retrieval did not rank the matching document first")
	}
	t.Logf("HNSW vector-only retrieval returned the matching synthetic document using configuration %d at %d dimensions", configuration.ID, dimension)
}
