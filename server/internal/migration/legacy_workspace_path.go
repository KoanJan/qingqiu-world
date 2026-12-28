package migration

import (
	"path/filepath"
	"strconv"

	"qingqiu-world-server/internal/service/aos"
)

// legacySessionWorkspacePath identifies the pre-0.1.19 resource directory
// while importing or registering existing data. Runtime uses Workspace records.
func legacySessionWorkspacePath(personID, sessionID int64) string {
	return filepath.Join(legacySessionWorkspaceRoot(personID), strconv.FormatInt(sessionID, 10))
}

// legacySessionWorkspaceRoot locates the old Session-partitioned branch.
func legacySessionWorkspaceRoot(personID int64) string {
	return filepath.Join(aos.GetAgentOwnedSpacePath(personID), "work")
}

// legacySessionMetaDir identifies the metadata paired with an old Session
// directory while importing files. Runtime resolves it through Workspace.
func legacySessionMetaDir(personID, sessionID int64) string {
	return filepath.Join(aos.GetAgentMetaPath(personID), "work", strconv.FormatInt(sessionID, 10), ".meta")
}

// Historical SQL callbacks use the same staged AOS for imports and registration.
func legacyResourceRoot(personID int64, files *ReleaseFiles) string {
	if files == nil {
		return aos.GetAgentOwnedSpacePath(personID)
	}
	return filepath.Join(GetTmpAOSRoot(files.root), strconv.FormatInt(personID, 10))
}

func legacyMetaRoot(personID int64, files *ReleaseFiles) string {
	if files == nil {
		return aos.GetAgentMetaPath(personID)
	}
	return filepath.Join(files.stage("aosmeta"), strconv.FormatInt(personID, 10))
}

func legacyWorkRoot(personID int64, files *ReleaseFiles) string {
	return filepath.Join(legacyResourceRoot(personID, files), "work")
}
