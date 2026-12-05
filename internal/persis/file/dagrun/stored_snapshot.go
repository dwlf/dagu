// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

const snapshotEntryLimit = 4096
const snapshotByteLimit = 4 << 20

type snapshotDirectory struct {
	path string
	info os.FileInfo
}
type snapshotScan struct {
	remaining int
	dirs      []snapshotDirectory
}

// ObserveStoredStatus reads a bounded exact persisted attempt without repair.
func (store *Store) ObserveStoredStatus(
	ctx context.Context, ref ir.DAGRunRef,
) (*persis.StoredRunEvidence, error) {
	if ref.Name == "" || ref.ID == "" || ref.ID == "latest" {
		return nil, errors.New("invalid exact run")
	}
	root := store.dataRoot(ref.Name)
	scan := &snapshotScan{remaining: snapshotEntryLimit}
	path, attemptID, err := scan.findAttempt(ctx, root.dagRunsDir, ref.ID)
	if err != nil {
		return nil, err
	}
	status, nodes, err := readSnapshotStatus(ctx, path)
	if err != nil {
		return nil, err
	}
	if !validSnapshotIdentity(status, ref, attemptID) {
		return nil, errors.New("incomplete stored snapshot")
	}
	if err := scan.unchanged(ctx); err != nil {
		return nil, err
	}
	return &persis.StoredRunEvidence{Status: status, Nodes: nodes}, nil
}

func validSnapshotIdentity(status *ir.DAGRunStatus, ref ir.DAGRunRef, attemptID string) bool {
	if status.Name != ref.Name || status.DAGRunID != ref.ID || status.AttemptID != attemptID {
		return false
	}
	if status.Status < ir.NotStarted || status.Status > ir.Rejected {
		return false
	}
	return status.Root == ref && status.Parent.Zero()
}

func (s *snapshotScan) findAttempt(ctx context.Context, root, id string) (string, string, error) {
	runs, err := s.findRuns(ctx, root, id, 0)
	if err != nil || len(runs) != 1 {
		return "", "", errors.New("incomplete stored snapshot")
	}
	entries, err := s.readDir(ctx, runs[0])
	if err != nil {
		return "", "", errors.New("incomplete stored snapshot")
	}
	latest, err := selectSnapshotAttempt(entries)
	if err != nil {
		return "", "", err
	}
	attemptID, ok := attemptIDFromDir(latest)
	if !ok || attemptID == "" {
		return "", "", errors.New("incomplete stored snapshot")
	}
	return filepath.Join(runs[0], latest, JSONLStatusFile), attemptID, nil
}

func selectSnapshotAttempt(entries []os.DirEntry) (string, error) {
	latest, hidden := "", ""
	for _, entry := range entries {
		name := entry.Name()
		if !looksLikeAttempt(name) {
			continue
		}
		if !validAttemptEntry(entry) {
			return "", errors.New("incomplete stored snapshot")
		}
		if strings.HasPrefix(name, ".") {
			hidden = newerSnapshotAttempt(hidden, name)
			continue
		}
		latest = newerSnapshotAttempt(latest, name)
	}
	if unresolvedHiddenAttempt(hidden, latest) {
		return "", errors.New("incomplete stored snapshot")
	}
	return latest, nil
}

func validAttemptEntry(entry os.DirEntry) bool {
	id, ok := attemptIDFromDir(entry.Name())
	return entry.IsDir() && ok && id != ""
}

func looksLikeAttempt(name string) bool {
	name = strings.TrimLeft(name, ".")
	return strings.HasPrefix(name, AttemptDirPrefix) || strings.HasPrefix(name, LegacyAttemptDirPrefix)
}

func newerSnapshotAttempt(current, candidate string) string {
	if current == "" || attemptDirNewer(candidate, current) {
		return candidate
	}
	return current
}

func unresolvedHiddenAttempt(hidden, latest string) bool {
	if hidden == "" {
		return false
	}
	if latest == "" {
		return true
	}
	return !attemptDirOlder(hidden, latest)
}

func (s *snapshotScan) findRuns(ctx context.Context, path, id string, depth int) ([]string, error) {
	entries, err := s.readDir(ctx, path)
	if err != nil {
		return nil, err
	}
	var found []string
	for _, entry := range entries {
		name := entry.Name()
		if depth == 3 {
			match, err := matchingSnapshotRun(entry, path, id)
			if err != nil {
				return nil, err
			}
			found = append(found, match...)
			continue
		}
		if !validSnapshotDirectory(depth, name) {
			continue
		}
		if !entry.IsDir() {
			return nil, errors.New("incomplete stored snapshot")
		}
		next, err := s.findRuns(ctx, filepath.Join(path, name), id, depth+1)
		if err != nil {
			return nil, err
		}
		found = append(found, next...)
	}

	return found, nil
}

func matchingSnapshotRun(entry os.DirEntry, path, id string) ([]string, error) {
	name := entry.Name()
	if isMatchingDAGRunDir(name, id) {
		if !entry.IsDir() {
			return nil, errors.New("incomplete stored snapshot")
		}
		return []string{filepath.Join(path, name)}, nil
	}
	if reDAGRunDir.MatchString(name) {
		return nil, nil
	}
	if looksLikeRun(name, id) {
		return nil, errors.New("incomplete stored snapshot")
	}
	return nil, nil
}

func looksLikeRun(name, id string) bool {
	return strings.HasPrefix(name, DAGRunDirPrefix) && strings.HasSuffix(name, "_"+id)
}

func validSnapshotDirectory(depth int, name string) bool {
	switch depth {
	case 0:
		return reYear.MatchString(name)
	case 1:
		return reMonth.MatchString(name)
	case 2:
		return reDay.MatchString(name)
	default:
		return false
	}
}

func (s *snapshotScan) readDir(ctx context.Context, path string) ([]os.DirEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := os.Open(path) // #nosec G304 -- Path is derived from the run root and checked below.
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	before, err := openedSnapshotDirectory(f, path)
	if err != nil {
		return nil, err
	}
	entries, err := f.ReadDir(s.remaining + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(entries) > s.remaining {
		return nil, errors.New("snapshot work limit exceeded")
	}
	s.remaining -= len(entries)
	s.dirs = append(s.dirs, snapshotDirectory{path: path, info: before})
	return entries, nil
}

func openedSnapshotDirectory(f *os.File, path string) (os.FileInfo, error) {
	before, err := f.Stat()
	if err != nil {
		return nil, err
	}
	original, err := os.Lstat(path)
	if err != nil || !before.IsDir() || !os.SameFile(before, original) {
		return nil, errors.New("incomplete stored snapshot")
	}
	return before, nil
}

func (s *snapshotScan) unchanged(ctx context.Context) error {
	for _, dir := range s.dirs {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := os.Lstat(dir.path)
		if err != nil || !os.SameFile(dir.info, info) || !dir.info.ModTime().Equal(info.ModTime()) {
			return errors.New("stored snapshot changed during observation")
		}
	}
	return nil
}

func readSnapshotStatus(
	ctx context.Context, path string,
) (*ir.DAGRunStatus, json.RawMessage, error) {
	data, err := readSnapshotBytes(ctx, path)
	if err != nil {
		return nil, nil, err
	}
	return parseSnapshotLines(ctx, data)
}

func readSnapshotBytes(ctx context.Context, path string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := os.Open(path) // #nosec G304 -- Path is derived from the run root and checked below.
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return readSnapshotFile(f, path)
}

func readSnapshotFile(f *os.File, path string) ([]byte, error) {
	before, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > snapshotByteLimit {
		return nil, errors.New("incomplete stored snapshot")
	}
	if !snapshotPathMatches(path, before) {
		return nil, errors.New("incomplete stored snapshot")
	}
	data, err := io.ReadAll(io.LimitReader(f, snapshotByteLimit+1))
	if err != nil {
		return nil, err
	}
	if !snapshotFileUnchanged(f, path, before, data) {
		return nil, errors.New("incomplete stored snapshot")
	}
	if !validSnapshotBytes(data) {
		return nil, errors.New("incomplete stored snapshot")
	}
	return data, nil
}

func validSnapshotBytes(data []byte) bool {
	return len(data) > 0 && data[len(data)-1] == '\n'
}

func snapshotPathMatches(path string, info os.FileInfo) bool {
	current, err := os.Lstat(path)
	return err == nil && os.SameFile(info, current)
}

func snapshotFileUnchanged(f *os.File, path string, before os.FileInfo, data []byte) bool {
	after, err := f.Stat()
	if err != nil {
		return false
	}
	pathInfo, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, pathInfo) {
		return false
	}
	return before.Size() == after.Size() && int64(len(data)) == before.Size() &&
		before.ModTime().Equal(after.ModTime())
}

func parseSnapshotLines(
	ctx context.Context, data []byte,
) (*ir.DAGRunStatus, json.RawMessage, error) {
	var latest *ir.DAGRunStatus
	var nodes json.RawMessage
	for len(data) > 0 {
		line, rest, found := bytes.Cut(data, []byte{'\n'})
		if !found {
			return nil, nil, errors.New("incomplete stored snapshot")
		}
		data = rest
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if len(line) == 0 {
			continue
		}
		var err error
		latest, nodes, err = parseSnapshotLine(line)
		if err != nil {
			return nil, nil, err
		}
	}
	if latest == nil {
		return nil, nil, errors.New("incomplete stored snapshot")
	}
	return latest, nodes, nil
}

func parseSnapshotLine(line []byte) (*ir.DAGRunStatus, json.RawMessage, error) {
	if err := persis.ValidateEvidenceJSON(line); err != nil {
		return nil, nil, errors.New("incomplete stored snapshot")
	}
	status, err := ir.StatusFromJSON(string(line))
	if err != nil {
		return nil, nil, errors.New("incomplete stored snapshot")
	}
	var snapshot struct {
		Nodes  json.RawMessage `json:"nodes"`
		Status json.RawMessage `json:"status"`
	}
	if err := json.Unmarshal(line, &snapshot); err != nil {
		return nil, nil, err
	}
	if len(snapshot.Status) == 0 || bytes.Equal(snapshot.Status, []byte("null")) {
		return nil, nil, errors.New("incomplete stored snapshot")
	}
	return status, snapshot.Nodes, nil
}
