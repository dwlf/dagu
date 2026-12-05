// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

func TestStoredSnapshotRejectsUnresolvedAttempt(t *testing.T) {
	root := t.TempDir()
	ref := ir.NewDAGRunRef("board-land", "synthetic-run")
	runDir := filepath.Join(
		root, "board-land", "dag-runs", "2026", "01", "01", "dag-run_20260101_000000Z_synthetic-run",
	)
	attemptDir := filepath.Join(runDir, "a_20260101_000000_000Z_attempt")
	require.NoError(t, os.MkdirAll(attemptDir, 0700))
	status := ir.DAGRunStatus{
		Root: ref, Name: ref.Name, DAGRunID: ref.ID, AttemptID: "attempt", Status: ir.Running,
	}
	body, err := json.Marshal(status)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(attemptDir, "status.jsonl"), append(body, '\n'), 0600))
	require.NoError(t, os.Mkdir(filepath.Join(runDir, "a_malformed"), 0700))
	_, err = NewStore(root).ObserveStoredStatus(context.Background(), ref)
	require.Error(t, err)
}
