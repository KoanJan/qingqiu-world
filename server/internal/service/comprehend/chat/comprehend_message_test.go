package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/eventqueue"
	"qingqiu-world-server/internal/service/llm"
)

// Comprehension preserves the observed conversation and runs a model only
// when history or knowledge-base retrieval needs planning.
func TestComprehendMessagePreservesContextAndRetrieval(t *testing.T) {
	settings := config.Get()
	oldWindow := settings.SummaryWindowSize
	settings.SummaryWindowSize = 6
	t.Cleanup(func() { settings.SummaryWindowSize = oldWindow })

	for _, spec := range []struct {
		name         string
		messageCount int
		grantKB      bool
		wantRequests int32
	}{
		{"short conversation", 2, false, 0},
		{"narrative window", 6, false, 1},
		{"short conversation with KB", 2, true, 1},
	} {
		t.Run(spec.name, func(t *testing.T) {
			db, err := gorm.Open(sqlite.Open(t.TempDir()+"/comprehend.db"), &gorm.Config{})
			if err != nil {
				t.Fatal(err)
			}
			if err := db.AutoMigrate(&model.Person{}, &model.Session{}, &model.ParticipantSession{}, &model.Message{},
				&model.Event{}, &model.AgentObservation{}, &model.Summary{}, &model.AgentNarrative{},
				&model.KnowledgeBase{}, &model.KBAccess{}, &model.ModelCapability{}); err != nil {
				t.Fatal(err)
			}
			previousDB := database.DB
			database.DB = db
			t.Cleanup(func() { database.DB = previousDB })
			create := func(value any) {
				t.Helper()
				if err := db.Create(value).Error; err != nil {
					t.Fatal(err)
				}
			}
			create(&model.Person{ID: 1, Name: "Agent", Type: model.PersonTypeAI})
			create(&model.Person{ID: 2, Name: "Peer", Type: model.PersonTypeHuman})
			create(&model.Session{ID: 10})
			create(&model.ParticipantSession{SessionID: 10, ParticipantID: 1, LastReadMessageID: 1})
			for i := 1; i <= spec.messageCount; i++ {
				create(&model.Message{ID: int64(i), SessionID: 10, PersonID: 2, Content: fmt.Sprintf("speech-%d", i)})
				create(&model.Event{ID: int64(i), EventType: model.EventTypeMessage, RefID: int64(i)})
			}
			create(&model.AgentObservation{PersonID: 1, EventID: 1})
			create(&model.Summary{SessionID: 10, Version: 1, Content: "Earlier context"})
			create(&model.AgentNarrative{SessionID: 10, PersonID: 1, SummaryVersion: 1, Content: "Earlier context"})
			if spec.grantKB {
				create(&model.KnowledgeBase{ID: 7, Name: "Reference library"})
				create(&model.KBAccess{PersonID: 1, KBID: 7})
			}

			var requests atomic.Int32
			modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				var request struct {
					ResponseFormat struct {
						JSONSchema struct {
							Name string `json:"name"`
						} `json:"json_schema"`
					} `json:"response_format"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				if request.ResponseFormat.JSONSchema.Name != "QueryPreprocessingOutput" {
					t.Errorf("unexpected model request: %+v", request)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []any{map[string]any{"message": map[string]any{"role": "assistant",
						"content": `{"knowledge_base_query":"reference question","knowledge_base_ids":[7,99],"history_search_keywords":["earlier detail"]}`}}},
				})
			}))
			t.Cleanup(modelServer.Close)
			// The stub has known JSON-schema support. Load that fixture as at
			// startup so capability discovery cannot leave an asynchronous DB
			// write running after this subtest restores DB and removes its files.
			create(&model.ModelCapability{BaseURL: modelServer.URL, ModelID: "fixture", SupportsJSONSchema: 1})
			llm.LoadCapabilityCache()

			description, result := ComprehendMessage(context.Background(),
				&eventqueue.AgentEvent{Type: eventqueue.EventTypeNewPrivateChatMessage, SessionID: 10},
				&model.AgentConfig{PersonID: 1},
				&model.LLMConfig{BaseURL: modelServer.URL, ModelID: "fixture", APIKey: "test"})
			if got := requests.Load(); got != spec.wantRequests {
				t.Fatalf("model requests = %d, want %d", got, spec.wantRequests)
			}
			if result.ReadMessageRange != [2]int64{1, int64(spec.messageCount)} || len(result.ReadMessageIDs) != spec.messageCount-1 {
				t.Fatalf("unread batch changed: %+v", result)
			}
			if strings.Contains(description, "speech-1") || !strings.Contains(description, fmt.Sprintf("speech-%d", spec.messageCount)) {
				t.Fatalf("event does not describe only the unread batch: %s", description)
			}
			if len(result.RecentMessages) != spec.messageCount || result.RecentMessages[0].Content != "speech-1" {
				t.Fatalf("observed antecedent or current messages missing: %+v", result.RecentMessages)
			}
			wantNarrative := ""
			if spec.messageCount >= settings.SummaryWindowSize {
				wantNarrative = "Earlier context"
			}
			if result.Narrative != wantNarrative {
				t.Fatalf("narrative = %q, want %q", result.Narrative, wantNarrative)
			}
			if spec.wantRequests == 0 {
				if result.HistorySearch != nil || result.KBRetrieval != nil {
					t.Fatalf("unrequested retrieval was introduced: %+v", result)
				}
			} else if result.HistorySearch == nil || !reflect.DeepEqual(result.HistorySearch.Keywords, []string{"earlier detail"}) {
				t.Fatalf("history retrieval hints lost: %+v", result.HistorySearch)
			}
			if spec.grantKB {
				if result.KBRetrieval == nil || result.KBRetrieval.Query != "reference question" || !reflect.DeepEqual(result.KBRetrieval.KnowledgeBaseIDs, []int64{7}) {
					t.Fatalf("authorized KB intent changed: %+v", result.KBRetrieval)
				}
			} else if result.KBRetrieval != nil {
				t.Fatalf("KB retrieval without a grant: %+v", result.KBRetrieval)
			}
		})
	}
}
