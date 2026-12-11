// Package paths defines the DATA_ROOT-relative locations owned by KB storage.
package paths

import (
	"fmt"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// Upload returns the persisted location for an upload's server-generated filename.
func Upload(kbID int64, filename string) string {
	return path.Join("kb", strconv.FormatInt(kbID, 10), "files", filename)
}

// ResolveUpload checks that the stored file belongs to the document's KB.
func ResolveUpload(root string, kbID int64, stored string) (string, error) {
	name := path.Base(stored)
	localPath, err := filepath.Localize(stored)
	if err != nil || kbID <= 0 || strings.ContainsRune(name, '\\') || stored != Upload(kbID, name) {
		return "", fmt.Errorf("invalid stored upload location for knowledge base %d", kbID)
	}
	return filepath.Join(root, localPath), nil
}

// Graph returns the persisted location for an embedding configuration's KB index.
func Graph(kbID, configID int64) string {
	name := "index.bin"
	if configID != 0 {
		name = fmt.Sprintf("index.%d.bin", configID)
	}
	return path.Join("kb", strconv.FormatInt(kbID, 10), name)
}
