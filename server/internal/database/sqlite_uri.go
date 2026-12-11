package database

import (
	"net/url"
	"path"
	"path/filepath"
)

// MainSQLiteFileURI uses the same connection options for active and staged databases.
func MainSQLiteFileURI(path string) (string, error) {
	return SQLiteFileURI(path, "_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_txlock=immediate")
}

// SQLiteFileURI resolves a filesystem path for SQLite without persisting it.
func SQLiteFileURI(filename, query string) (string, error) {
	absolute, err := filepath.Abs(filename)
	if err != nil {
		return "", err
	}
	uriPath := filepath.ToSlash(absolute)
	// File URIs require a slash-rooted path, including paths with a Windows drive.
	if !path.IsAbs(uriPath) {
		uriPath = "/" + uriPath
	}
	return (&url.URL{Scheme: "file", Path: uriPath, RawQuery: query}).String(), nil
}
