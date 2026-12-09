// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// loadCoveredDay bypasses summaries: a stale index cannot attest that a
// candidate's current status is readable. Errors are intentionally generic.
func (it *dagRunStatusIterator) loadCoveredDay(ctx context.Context, dayPath string, entries []os.DirEntry, before time.Time) ([]dagRunListItem, error) {
	var items []dagRunListItem
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), DAGRunDirPrefix) {
			continue
		}
		run, err := NewDAGRun(filepath.Join(dayPath, entry.Name()))
		if err != nil {
			return nil, errors.New("incomplete run coverage")
		}
		if !it.allowsTimestamp(run.timestamp, before) {
			continue
		}
		if it.opts.DAGRunID != "" && !strings.Contains(run.dagRunID, it.opts.DAGRunID) {
			continue
		}
		status, err := coveredStatus(ctx, run)
		if err != nil {
			return nil, err
		}
		if status == nil {
			continue
		}
		if status.Name != it.opts.ExactName || status.DAGRunID != run.dagRunID {
			return nil, errors.New("incomplete run coverage")
		}
		labels := ir.NewLabels(status.Labels)
		if !labels.MatchesFilters(it.labelFilters) || !it.opts.WorkspaceFilter.MatchesLabels(labels) {
			continue
		}
		if it.hasStatusFilter {
			if _, ok := it.statusesFilter[status.Status]; !ok {
				continue
			}
		}
		if it.opts.Name != "" && !containsFold(status.Name, it.opts.Name) {
			continue
		}
		items = append(items, dagRunListItem{Key: dagRunListKey{Timestamp: run.timestamp.UTC(), Name: status.Name, DAGRunID: status.DAGRunID}, Status: status})
	}
	sortDayItems(items)
	return items, nil
}

func coveredStatus(ctx context.Context, run *DAGRun) (*ir.DAGRunStatus, error) {
	dirs, err := run.listAttemptDirs()
	if err != nil {
		return nil, errors.New("incomplete run coverage")
	}
	for _, dir := range dirs {
		if strings.HasPrefix(dir, ".") {
			continue
		}
		attempt, err := NewAttempt(filepath.Join(run.baseDir, dir, JSONLStatusFile), nil)
		if err != nil {
			return nil, errors.New("incomplete run coverage")
		}
		status, err := readCoveredStatus(ctx, attempt.file)
		if err != nil {
			return nil, errors.New("incomplete run coverage")
		}
		return status, nil
	}
	if len(dirs) > 0 {
		return nil, nil
	}
	return nil, errors.New("incomplete run coverage")
}

func readCoveredStatus(ctx context.Context, path string) (*ir.DAGRunStatus, error) {
	file, err := openStatusFileWithRetry(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	var offset int64
	var latest *ir.DAGRunStatus
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line, next, err := readLineFrom(file, offset)
		if errors.Is(err, io.EOF) {
			if len(line) != 0 || latest == nil {
				return nil, errors.New("incomplete status")
			}
			return latest, nil
		}
		if err != nil {
			return nil, err
		}
		offset = next
		if len(line) == 0 {
			continue
		}
		latest, err = ir.StatusFromJSON(string(line))
		if err != nil {
			return nil, err
		}
	}
}

// readLineFrom reads one line starting at offset and returns it without its
// newline, the offset after it, and io.EOF when the line has no newline.
func readLineFrom(f *os.File, offset int64) ([]byte, int64, error) {
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, offset, err
	}
	line, err := bufio.NewReader(f).ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, offset, err
	}
	next := offset + int64(len(line))
	if len(line) > 0 && line[len(line)-1] == '\n' {
		line = line[:len(line)-1]
	}
	return line, next, err
}
