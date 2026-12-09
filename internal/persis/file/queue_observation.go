// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/persis"
)

const maxObservedQueueEntries = 256
const maxObservedQueueBytes = 2 << 20

// ObserveQueueRecords reads a bounded queue directory without touching its index.
func (c *Collection) ObserveQueueRecords(
	ctx context.Context, name string,
) ([]*persis.Record, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\\`) {
		return nil, errors.New("invalid queue name")
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	dir, err := pathUnderRoot(c.dir, name, name, "queue name")
	if err != nil {
		return nil, err
	}
	return observeQueueDir(ctx, strings.TrimSuffix(dir, ".json"), name)
}

func observeQueueDir(ctx context.Context, dir, name string) ([]*persis.Record, error) {
	f, before, err := openQueueDir(dir)
	if err != nil || f == nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	entries, err := f.ReadDir(maxObservedQueueEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(entries) > maxObservedQueueEntries {
		return nil, errors.New("incomplete queue observation")
	}
	records, err := readQueueEntries(ctx, entries, dir, name)
	if err != nil {
		return nil, err
	}
	if !queueDirectoryUnchanged(dir, before) {
		return nil, errors.New("queue changed during observation")
	}
	return records, nil
}

func queueDirectoryUnchanged(dir string, before os.FileInfo) bool {
	after, err := os.Lstat(dir)
	return err == nil && os.SameFile(before, after) && before.ModTime().Equal(after.ModTime())
}

func openQueueDir(dir string) (*os.File, os.FileInfo, error) {
	f, err := os.Open(dir) // #nosec G304 -- Queue path is confined and its inode checked below.
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	before, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	pathInfo, err := os.Lstat(dir)
	if err != nil || !before.IsDir() || !os.SameFile(before, pathInfo) {
		_ = f.Close()
		return nil, nil, errors.New("incomplete queue observation")
	}
	return f, before, nil
}

func readQueueEntries(
	ctx context.Context, entries []os.DirEntry, dir, name string,
) ([]*persis.Record, error) {
	records := make([]*persis.Record, 0, len(entries))
	remaining := maxObservedQueueBytes
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		filename := entry.Name()
		if !strings.HasPrefix(filename, "item_") && filename != ".queue-index.json" {
			continue
		}
		if !strings.HasSuffix(filename, ".json") || !entry.Type().IsRegular() {
			return nil, errors.New("incomplete queue observation")
		}
		record, err := readObservedQueueRecord(
			filepath.Join(dir, filename), name+"/"+strings.TrimSuffix(filename, ".json"), remaining,
		)
		if err != nil {
			return nil, err
		}
		remaining -= len(record.Data)
		records = append(records, record)
	}
	return records, nil
}

func readObservedQueueRecord(path, id string, remaining int) (*persis.Record, error) {
	f, err := os.Open(path) // #nosec G304 -- Queue entry inode is checked before reading.
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	before, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > int64(remaining) {
		return nil, errors.New("incomplete queue observation")
	}
	if !queuePathMatches(path, before) {
		return nil, errors.New("incomplete queue observation")
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(remaining)+1))
	if err != nil {
		return nil, err
	}
	if !queueRecordUnchanged(f, path, before, data) {
		return nil, errors.New("queue record changed during observation")
	}
	return &persis.Record{
		ID: id, Data: data, CreatedAt: before.ModTime().UTC(), UpdatedAt: before.ModTime().UTC(),
	}, nil
}

func queuePathMatches(path string, info os.FileInfo) bool {
	current, err := os.Lstat(path)
	return err == nil && os.SameFile(info, current)
}

func queueRecordUnchanged(f *os.File, path string, before os.FileInfo, data []byte) bool {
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
