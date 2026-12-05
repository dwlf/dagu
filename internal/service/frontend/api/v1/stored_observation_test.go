// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	openapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
)

func TestStoredEvidenceDoesNotRepair(t *testing.T) {
	root := t.TempDir()
	ref := ir.NewDAGRunRef("board-land", "synthetic-run")
	status := ir.DAGRunStatus{
		Root: ref, Name: ref.Name, DAGRunID: ref.ID, AttemptID: "attempt", Status: ir.Running,
		PID: ir.PID(2147483647), StartedAt: "2026-01-01T00:00:00Z",
		Nodes: []*ir.Node{{
			Step: ir.Step{Name: "inspect", Commands: []ir.CommandEntry{{
				Command: "/usr/bin/env", Args: []string{"true"},
			}}}, Status: ir.NodeRunning, StartedAt: "2026-01-01T00:00:00Z",
		}},
	}
	body, err := json.Marshal(status)
	require.NoError(t, err)
	body = append(body, '\n')
	statusPath := filepath.Join(
		root, "dag-runs", "board-land", "dag-runs", "2026", "01", "01",
		"dag-run_20260101_000000Z_synthetic-run", "a_20260101_000000_000Z_attempt", "status.jsonl",
	)
	require.NoError(t, os.MkdirAll(filepath.Dir(statusPath), 0700))
	require.NoError(t, os.WriteFile(statusPath, body, 0600))
	repository := persis.NewDAGRunRepository(
		filedagrun.NewStore(filepath.Join(root, "dag-runs")), nil, persis.DAGRunRepositoryOptions{},
	)
	a := &API{
		dagRunRepository: repository,
		queueStore:       store.NewQueueStore(file.NewCollection(filepath.Join(root, "queue"))),
	}
	handler := openapi.Handler(openapi.NewStrictHandler(a, nil))
	response := httptest.NewRecorder()
	request := httptest.NewRequest(
		http.MethodGet, "/dag-runs/board-land/synthetic-run/stored-snapshot", nil,
	)
	handler.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code)
	var result struct {
		Status    int    `json:"status"`
		StartedAt string `json:"startedAt"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
	require.Equal(t, int(ir.Running), result.Status)
	require.Equal(t, status.StartedAt, result.StartedAt)
	after, err := os.ReadFile(statusPath)
	require.NoError(t, err)
	require.Equal(t, body, after)
}
