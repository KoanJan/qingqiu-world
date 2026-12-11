package handler

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"qingqiu-world-server/internal/api/response"
	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/model"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestUserProfileDistinguishesEmptyFromReadFailure(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "profile.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	previous := database.DB
	database.DB = db
	t.Cleanup(func() {
		database.DB = previous
		if conn, err := db.DB(); err == nil {
			_ = conn.Close()
		}
	})
	r := gin.New()
	r.GET("/api/user-profile", (&Handler{}).GetUserProfile)
	read := func() (int, map[string]any) {
		t.Helper()
		recorder := httptest.NewRecorder()
		r.ServeHTTP(recorder, httptest.NewRequest("GET", "/api/user-profile", nil))
		var envelope struct {
			Code int
			Data map[string]any
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		return envelope.Code, envelope.Data
	}

	if code, data := read(); code != response.CodeInternalError || data != nil {
		t.Fatalf("failed read is reported as an empty profile: %v %v", code, data)
	}
	if err := db.AutoMigrate(&model.Person{}); err != nil {
		t.Fatal(err)
	}
	if code, data := read(); code != response.CodeSuccess || data == nil || len(data) != 0 {
		t.Fatalf("missing profile is not reported as empty: %v %v", code, data)
	}
	person := model.Person{Name: "test", Type: model.PersonTypeHuman}
	if err := db.Create(&person).Error; err != nil {
		t.Fatal(err)
	}
	if code, data := read(); code != response.CodeSuccess || data["id"] != float64(person.ID) {
		t.Fatalf("existing profile was not returned: %v %v", code, data)
	}
}
