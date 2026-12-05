// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

type queueRecordObserver interface {
	ObserveQueueRecords(context.Context, string) ([]*persis.Record, error)
}

// ObserveMembership examines committed queue records without using the read index.
// A false result is complete only if the saved index agrees with all records.
func (s *QueueStore) ObserveMembership(
	ctx context.Context, name string, ref ir.DAGRunRef,
) (bool, [32]byte, error) {
	observer, ok := s.col.(queueRecordObserver)
	if !ok {
		return false, [32]byte{}, errors.New("queue observation unavailable")
	}
	records, err := observer.ObserveQueueRecords(ctx, name)
	if err != nil {
		return false, [32]byte{}, err
	}
	member, err := matchQueueRecords(records, name, ref)
	if err != nil {
		return false, [32]byte{}, err
	}
	fingerprint, err := queueEvidenceFingerprint(records)
	return member, fingerprint, err
}

func queueEvidenceFingerprint(records []*persis.Record) ([32]byte, error) {
	sort.Slice(records, func(i, j int) bool { return records[i].ID < records[j].ID })
	data, err := json.Marshal(records)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(data), nil
}

func matchQueueRecords(records []*persis.Record, name string, ref ir.DAGRunRef) (bool, error) {
	var index *persis.Record
	ids := make(map[string]bool)
	matches := 0
	for _, rec := range records {
		if rec == nil {
			return false, errors.New("incomplete queue observation")
		}
		if rec.ID == queueIndexRecordID(name) {
			index = rec
			continue
		}
		item, data, err := readQueueEvidence(rec, name)
		if err != nil {
			return false, err
		}
		if ids[item.id] {
			return false, errors.New("incomplete queue observation")
		}
		ids[item.id] = true
		if *data == ref {
			matches++
		}
	}
	return finishQueueMatch(matches, index, ids)
}

func finishQueueMatch(matches int, index *persis.Record, ids map[string]bool) (bool, error) {
	if matches > 1 {
		return false, errors.New("incomplete queue observation")
	}
	if matches == 1 {
		return true, nil
	}
	if !queueIndexMatches(index, ids) {
		return false, errors.New("incomplete queue observation")
	}
	return false, nil
}

func readQueueEvidence(rec *persis.Record, name string) (*queueItem, *ir.DAGRunRef, error) {
	if err := persis.ValidateEvidenceJSON(rec.Data); err != nil {
		return nil, nil, errors.New("incomplete queue observation")
	}
	var payload queueItemPayload
	if err := persis.Decode(rec, &payload); err != nil {
		return nil, nil, errors.New("incomplete queue observation")
	}
	if !validQueuePayload(payload) {
		return nil, nil, errors.New("incomplete queue observation")
	}
	item, err := queueItemFromRecord(rec)
	if err != nil {
		return nil, nil, errors.New("incomplete queue observation")
	}
	data, err := item.Data()
	if err != nil || data == nil {
		return nil, nil, errors.New("incomplete queue observation")
	}
	if !validQueueEvidence(rec, item, name, payload) {
		return nil, nil, errors.New("incomplete queue observation")
	}
	return item, data, nil
}

func validQueuePayload(payload queueItemPayload) bool {
	return payload.FileName != "" && !payload.QueuedAt.IsZero()
}

func validQueueEvidence(
	rec *persis.Record, item *queueItem, name string, payload queueItemPayload,
) bool {
	if item.queue != name || rec.ID != queueRecordID(name, item.id) {
		return false
	}
	return payload.FileName == item.id+".json" && queuePayloadMatches(item.id, payload)
}

func queueIndexMatches(rec *persis.Record, ids map[string]bool) bool {
	if rec == nil || persis.ValidateEvidenceJSON(rec.Data) != nil {
		return false
	}
	var idx queueReadIndex
	if persis.Decode(rec, &idx) != nil || idx.Version != queueIndexVersion || idx.Revision == 0 {
		return false
	}
	seen := make(map[string]bool)
	if !queueIndexEntriesMatch(idx.High, "item_high_", ids, seen) {
		return false
	}
	if !queueIndexEntriesMatch(idx.Low, "item_low_", ids, seen) {
		return false
	}
	return len(seen) == len(ids)
}

func queueIndexEntriesMatch(entries []string, prefix string, ids, seen map[string]bool) bool {
	for _, entry := range entries {
		if !strings.HasSuffix(entry, ".json") {
			return false
		}
		id := strings.TrimSuffix(entry, ".json")
		if !ids[id] || seen[id] || !strings.HasPrefix(id, prefix) {
			return false
		}
		seen[id] = true
	}
	return true
}

func queuePayloadMatches(id string, payload queueItemPayload) bool {
	matches := queueItemIDPattern.FindStringSubmatch(id)
	if len(matches) != 5 || matches[4] != payload.DAGRun.ID {
		return false
	}
	stamp, err := time.Parse(queueDateTimeUTC, matches[2])
	if err != nil {
		return false
	}
	nanos, err := strconv.Atoi(matches[3])
	if err != nil {
		return false
	}
	return stamp.Add(time.Duration(nanos)).Equal(payload.QueuedAt)
}
