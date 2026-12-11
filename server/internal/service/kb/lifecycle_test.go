package kb

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/embedding"
	"qingqiu-world-server/internal/service/kb/paths"
)

func TestKBStartupRecoversBeforeProcessingAndShutdownKeepsPendingUploads(t *testing.T) {
	if runIsolatedKBAcceptance(t) {
		return
	}
	started := make(chan struct{})
	stopped := make(chan struct{})
	var startOnce sync.Once
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		startOnce.Do(func() { close(started) })
		<-r.Context().Done()
	}))
	t.Cleanup(provider.Close)
	db := initializeKBAcceptance(t, 1000)
	Shutdown()
	serving := model.EmbeddingConfig{Name: "Fixture", BaseURL: provider.URL, ModelID: "test", EmbeddingDimension: 2,
		ProbeStatus: model.EmbeddingProbePassed, Frozen: true}
	mustKBAcceptance(t, db.Create(&serving).Error)
	mustKBAcceptance(t, db.Model(&model.EmbeddingSettings{}).Where("id=1").Update("active_config_id", serving.ID).Error)
	mustKBAcceptance(t, embedding.Restore())
	book, first := newAcceptanceDocument(t, db, "The first upload should be recovered at startup.")
	mustKBAcceptance(t, db.Model(&book).Update("index_type", model.KnowledgeBaseIndexTypeSwitching).Error)
	second := model.Document{KnowledgeBaseID: book.ID, Title: "second.txt", FilePath: paths.Upload(book.ID, "second.txt"),
		FileType: ".txt", Status: model.DocumentStatusPending, SourceKind: model.DocumentSourceKindLocalUpload}
	destination, err := ResolveDocumentSource(second)
	mustKBAcceptance(t, err)
	mustKBAcceptance(t, os.WriteFile(destination, []byte("The second upload remains in the queue."), 0600))
	mustKBAcceptance(t, db.Create(&second).Error)
	mustKBAcceptance(t, Start(context.Background(), 1000))
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("pending document was not re-enqueued at startup")
	}
	mustKBAcceptance(t, db.First(&book, book.ID).Error)
	mustKBAcceptance(t, db.First(&first, first.ID).Error)
	if book.IndexType != model.KnowledgeBaseIndexTypeFlat || first.Status != model.DocumentStatusProcessing {
		t.Fatalf("startup recovery order is incorrect: index=%v document=%v", book.IndexType, first.Status)
	}
	go func() {
		Shutdown()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("KB shutdown did not cancel and join the document worker")
	}
	mustKBAcceptance(t, db.First(&second, second.ID).Error)
	if second.Status != model.DocumentStatusPending {
		t.Fatalf("shutdown changed queued document status to %v", second.Status)
	}
	if err := SubmitDocument(second.ID); err == nil {
		t.Fatal("KB accepted an upload job after shutdown")
	}
}
