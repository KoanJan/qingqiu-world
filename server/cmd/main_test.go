package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"qingqiu-world-server/cmd/internal/startupprotocol"
	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/migration"
	"qingqiu-world-server/internal/migration/dev/unreleased"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/embedding"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestStartupRejectsNewerDatabaseBeforeMigration(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "data")
	const futureVersion = "1000.0.0"
	path := writeStartupVersionedDatabase(t, dataRoot, futureVersion)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	record := runRejectedStartup(t, dataRoot)
	if record.Code != "database_too_new" || record.Params["applicationVersion"] != config.AppVersion ||
		record.Params["databaseVersion"] != futureVersion {
		t.Fatalf("startup record = %+v", record)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("newer database changed during rejected startup: %v", err)
	}
	for _, name := range []string{"tz.txt", "data.bak", ".upgrade-state.json"} {
		if _, err := os.Lstat(filepath.Join(dataRoot, name)); !os.IsNotExist(err) {
			t.Fatalf("unexpected %s after rejected startup: %v", name, err)
		}
	}
}

func TestStartupReportsUnavailableTimezone(t *testing.T) {
	for _, file := range []struct {
		name, version, contents string
	}{
		{name: "missing during upgrade", version: "0.1.21"},
		{name: "invalid on same version", version: config.AppVersion, contents: "invalid-world-timezone"},
	} {
		t.Run(file.name, func(t *testing.T) {
			dataRoot := filepath.Join(t.TempDir(), "data")
			writeStartupVersionedDatabase(t, dataRoot, file.version)
			timezonePath := filepath.Join(dataRoot, "tz.txt")
			if file.contents != "" {
				if err := os.WriteFile(timezonePath, []byte(file.contents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			record := runRejectedStartup(t, dataRoot)
			if record.Code != "timezone_unavailable" || len(record.Params) != 0 || !strings.Contains(record.Diagnostic, timezonePath) {
				t.Fatalf("startup record = %+v", record)
			}
			if file.version != config.AppVersion {
				if _, err := os.Stat(filepath.Join(dataRoot, "data.bak", "db", "database.db")); err != nil {
					t.Fatalf("upgrade backup was not retained after timezone failure: %v", err)
				}
			}
		})
	}
}

func TestStartupReportsLegacyPathConflict(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "data")
	writeStartupVersionedDatabase(t, dataRoot, "0.1.21")
	record := runRejectedStartup(t, dataRoot, "AOS_ROOT="+dataRoot)
	if record.Code != "upgrade_path_conflict" || record.Params["variable"] != "AOS_ROOT" ||
		record.Params["path"] != dataRoot || record.Params["relatedPath"] != dataRoot {
		t.Fatalf("startup record = %+v", record)
	}
	if _, err := os.Lstat(filepath.Join(dataRoot, "data.bak")); !os.IsNotExist(err) {
		t.Fatalf("unexpected backup after preflight rejection: %v", err)
	}
}

func TestStartupKeepsBackupPathsInDiagnostics(t *testing.T) {
	path := filepath.Join("data.bak", "aos")
	err := startupFailure{startupprotocol.UpgradeBackupFailed, migration.UpgradePathError{Issue: migration.UpgradeSymbolicLink, Path: path}}
	var output bytes.Buffer
	if err := startupprotocol.Write(&output, startupErrorRecord(err)); err != nil {
		t.Fatal(err)
	}
	record := decodeStartupFailure(t, output.Bytes())
	if record.Code != "upgrade_backup_failed" || len(record.Params) != 0 || !strings.Contains(record.Diagnostic, path) {
		t.Fatalf("startup record = %+v", record)
	}
}

func writeStartupVersionedDatabase(t *testing.T, dataRoot, version string) string {
	t.Helper()
	path := filepath.Join(dataRoot, "db", "database.db")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	_, err = sqlDB.Exec("CREATE TABLE db_versions (id INTEGER PRIMARY KEY, version TEXT)")
	if err == nil {
		_, err = sqlDB.Exec("INSERT INTO db_versions (version) VALUES (?)", version)
	}
	if err = errors.Join(err, sqlDB.Close()); err != nil {
		t.Fatal(err)
	}
	return path
}

type observedStartupRecord struct {
	Code       string            `json:"code"`
	Diagnostic string            `json:"diagnostic"`
	Params     map[string]string `json:"params"`
}

func runRejectedStartup(t *testing.T, dataRoot string, environment ...string) observedStartupRecord {
	t.Helper()
	root := filepath.Dir(dataRoot)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestIsolatedServerChild$")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "QINGQIU_ISOLATED_SERVER_CHILD=1", "DATA_ROOT="+dataRoot,
		"AOS_ROOT=", "AOS_META_ROOT=", "JINSHU_ROOT=", "WORKSPACE_ROOT=", "PRIVATE_SPACE_ROOT=",
		"LOG_DIR="+filepath.Join(root, "logs"), "TEST_DATA_MODE=0", "DEV_DATA_MODE=0", "RELEASE_MIGRATION_ONLY=0")
	cmd.Env = append(cmd.Env, environment...)
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("startup exit = %v, want exit code 1\n%s", err, output)
	}
	return decodeStartupFailure(t, output)
}

func decodeStartupFailure(t *testing.T, output []byte) observedStartupRecord {
	t.Helper()
	var record observedStartupRecord
	for _, line := range strings.Split(string(output), "\n") {
		if payload, ok := strings.CutPrefix(line, "QINGQIU_STARTUP "); ok {
			if err := json.Unmarshal([]byte(payload), &record); err != nil {
				t.Fatal(err)
			}
		}
	}
	if record.Code == "" || record.Code == "ready" {
		t.Fatalf("missing startup failure record\n%s", output)
	}
	return record
}

// TestEmbeddingServiceIsOptionalAtStartup verifies that saved drafts do not
// configure ordinary calls and that a previously activated model can be restored.
func TestEmbeddingServiceIsOptionalAtStartup(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "startup.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.AutoMigrate(&model.EmbeddingConfig{}, &model.EmbeddingSettings{}, &model.EmbeddingRebuildItem{}); err != nil {
		t.Fatal(err)
	}
	previousDB := database.DB
	database.DB = db
	t.Cleanup(func() { database.DB = previousDB })
	settings := model.EmbeddingSettings{ID: 1}
	if err = db.Create(&settings).Error; err != nil {
		t.Fatal(err)
	}
	cfg := model.EmbeddingConfig{Name: "test", ModelID: "embedding-test", BaseURL: "https://example.invalid", EmbeddingDimension: 2, Frozen: true}
	if err = db.Create(&cfg).Error; err != nil {
		t.Fatal(err)
	}
	if err = embedding.Restore(); err != nil {
		t.Fatal(err)
	}
	if embedding.Available() {
		t.Fatal("unselected configuration became active")
	}
	if err = db.Model(&settings).Update("active_config_id", cfg.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err = embedding.Restore(); err != nil {
		t.Fatal(err)
	}
	if !embedding.Available() {
		t.Fatal("active configuration did not restore")
	}
	if err = db.Model(&settings).Update("active_config_id", 0).Error; err != nil {
		t.Fatal(err)
	}
	if err = embedding.Restore(); err != nil {
		t.Fatal(err)
	}
}

// TestReleaseOnlyModeRejectedForDevelopmentBuild proves that the promoter's
// environment switch cannot skip the developer lifecycle in a build that still
// carries development steps: release migrations must never run directly on
// developer data.
func TestReleaseOnlyModeRejectedForDevelopmentBuild(t *testing.T) {
	t.Setenv("RELEASE_MIGRATION_ONLY", "1")
	if len(unreleased.Registered()) == 0 {
		t.Skip("no development steps are registered in this build")
	}
	defer func() {
		cause := recover()
		if cause == nil || !strings.Contains(fmt.Sprint(cause), "reserved for released builds") {
			t.Fatalf("expected release-only mode to be refused, got %v", cause)
		}
	}()
	if releaseOnlyMode() {
		t.Fatal("release-only mode accepted a development build")
	}
}

// TestTestModeSelectionKeepsExistingModes checks that only explicit test mode
// opens test state and that conflicting switches fail before data is created.
func TestTestModeSelectionKeepsExistingModes(t *testing.T) {
	for _, tc := range []struct {
		name, test, dev, release string
		wantTest, wantError      bool
	}{
		{"app", "0", "0", "0", false, false},
		{"dev", "0", "1", "0", false, false},
		{"release only", "0", "0", "1", false, false},
		{"test", "1", "0", "0", true, false},
		{"test and dev", "1", "1", "0", false, true},
		{"test and release", "1", "0", "1", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runRoot := t.TempDir()
			root := filepath.Join(runRoot, "product")
			t.Setenv("DATA_ROOT", root)
			t.Setenv("TEST_DATA_MODE", tc.test)
			t.Setenv("DEV_DATA_MODE", tc.dev)
			t.Setenv("RELEASE_MIGRATION_ONLY", tc.release)
			t.Setenv("TEST_MIGRATION_STATE_PATH", filepath.Join(runRoot, "test-migrations.json"))
			config.Init()
			runner, err := prepareTestMigrations()
			if (err != nil) != tc.wantError || (runner != nil) != tc.wantTest {
				t.Fatalf("test selected = %v, error = %v", runner != nil, err)
			}
			if _, err := os.Stat(root); !os.IsNotExist(err) {
				t.Fatalf("mode selection created product data: %v", err)
			}
		})
	}
}

// TestUnreleasedNormalStartupStillRejectsUnmanagedData exercises the actual
// main entry before database initialization, without a test mode exemption.
func TestUnreleasedNormalStartupStillRejectsUnmanagedData(t *testing.T) {
	if len(unreleased.Registered()) == 0 {
		t.Skip("released build has no unreleased startup guard")
	}
	for _, tc := range []struct{ name, dev, message string }{
		{"app", "0", "requires explicit developer data mode"},
		{"dev", "1", "DEV_REPO_ROOT must identify the developer checkout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "product")
			t.Setenv("DATA_ROOT", root)
			t.Setenv("TEST_DATA_MODE", "0")
			t.Setenv("DEV_DATA_MODE", tc.dev)
			t.Setenv("DEV_REPO_ROOT", "")
			t.Setenv("RELEASE_MIGRATION_ONLY", "0")
			defer func() {
				if cause := recover(); cause == nil || !strings.Contains(fmt.Sprint(cause), tc.message) {
					t.Fatalf("startup guard = %v, want %q", cause, tc.message)
				}
				for _, path := range []string{root, root + ".developer-data"} {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatalf("rejected startup created %s: %v", path, err)
					}
				}
			}()
			main()
		})
	}
}
