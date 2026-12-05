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
	"time"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	fileruns "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/stretchr/testify/require"
)

func TestExactRunCoverageHTTP(t *testing.T) {
	root := t.TempDir()
	backend := fileruns.NewStore(root)
	repo := persis.NewDAGRunRepository(backend, fileruns.NewWorkDirStore(filepath.Join(root, "work"), root), persis.DAGRunRepositoryOptions{Location: time.UTC})
	a := &API{dagRunRepository: repo}
	handler := openapiv1.Handler(openapiv1.NewStrictHandler(a, nil))
	created := time.Now().Add(-time.Minute)
	for _, run := range []struct {
		name, id string
		status   ir.Status
	}{
		{"coverage", "queued", ir.Queued}, {"coverage", "running", ir.Running},
		{"coverage", "finished", ir.Succeeded}, {"coverage-other", "other", ir.Running},
	} {
		dag := &ir.DAG{Name: run.name}
		attempt, err := backend.CreateAttempt(t.Context(), persis.DAGRunCreateAttemptRequest{DAG: dag, Timestamp: created, DAGRunID: run.id})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(t.Context()))
		status := ir.InitialStatus(dag)
		status.DAGRunID, status.AttemptID, status.Status = run.id, attempt.ID(), run.status
		require.NoError(t, attempt.Write(t.Context(), status))
		require.NoError(t, attempt.Close(t.Context()))
	}
	get := func(path string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		return recorder
	}
	response := get("/dag-runs/coverage?requireCoverage=true&status=5&status=1")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var page openapiv1.DAGRunsPageResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &page))
	require.NotNil(t, page.CoverageComplete)
	require.True(t, *page.CoverageComplete)
	var ids []string
	for _, run := range page.DagRuns {
		ids = append(ids, run.DagRunId)
	}
	require.ElementsMatch(t, []string{"queued", "running"}, ids)
	response = get("/dag-runs/empty?requireCoverage=true&status=5&status=1")
	require.Equal(t, http.StatusOK, response.Code)
	require.Contains(t, response.Body.String(), `"coverageComplete":true`)
	paths, err := filepath.Glob(filepath.Join(root, "coverage", "dag-runs", "*", "*", "*", "dag-run_*_queued", "a_*", "status.jsonl"))
	require.NoError(t, err)
	require.Len(t, paths, 1)
	require.NoError(t, os.WriteFile(paths[0], []byte("not-json\n"), 0600))
	response = get("/dag-runs/coverage?requireCoverage=true&status=5&status=1")
	require.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"code":"internal_error"`)
	require.NotContains(t, response.Body.String(), root)
	response = get("/dag-runs/coverage?status=5&status=1")
	require.Equal(t, http.StatusOK, response.Code)
	require.NotContains(t, response.Body.String(), "coverageComplete")
}
