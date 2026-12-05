// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"time"

	openapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

const storedReadTimeout = 5 * time.Second
const storedResponseLimit = 256 * 1024

type queueMembershipObserver interface {
	ObserveMembership(context.Context, string, ir.DAGRunRef) (bool, [32]byte, error)
}

func validStoredID(value string) bool {
	return value != "" && len(value) <= 128 && value != "." && value != ".." && value != "latest" &&
		strings.TrimSpace(value) == value && !strings.ContainsAny(value, "/\\\x00")
}

var storedRunIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func validStoredRunID(value string) bool {
	return validStoredID(value) && storedRunIDPattern.MatchString(value)
}

func incompleteStoredError() openapi.Error {
	return openapi.Error{
		Code: openapi.ErrorCodeIncompleteEvidence, Message: "stored evidence incomplete or unavailable",
	}
}

func storedFailure(ctx context.Context) (int, openapi.Error) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return http.StatusGatewayTimeout, openapi.Error{
			Code: openapi.ErrorCodeTimeout, Message: "stored evidence timed out",
		}
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return statusClientClosedRequest, openapi.Error{
			Code: openapi.ErrorCodeTimeout, Message: "stored evidence request canceled",
		}
	}
	return http.StatusServiceUnavailable, incompleteStoredError()
}

func snapshotFailure(ctx context.Context) openapi.GetStoredRunSnapshotdefaultJSONResponse {
	status, body := storedFailure(ctx)
	return openapi.GetStoredRunSnapshotdefaultJSONResponse{StatusCode: status, Body: body}
}

var storedReadSlots = make(chan struct{}, 4)

type storedCallResult[T any] struct {
	value T
	err   error
}

func storedCall[T any](ctx context.Context, read func() (T, error)) (T, error) {
	var zero T
	select {
	case storedReadSlots <- struct{}{}:
	case <-ctx.Done():
		return zero, ctx.Err()
	}
	result := make(chan storedCallResult[T], 1)
	go func() {
		defer func() { <-storedReadSlots }()
		value, err := read()
		result <- storedCallResult[T]{value: value, err: err}
	}()
	select {
	case item := <-result:
		return item.value, item.err
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

func (a *API) readStoredSnapshot(
	ctx context.Context, ref ir.DAGRunRef,
) (*persis.StoredRunEvidence, error) {
	return storedCall(ctx, func() (*persis.StoredRunEvidence, error) {
		result, err := a.dagRunRepository.ObserveStoredStatus(ctx, ref)
		if err != nil || result == nil || result.Status == nil {
			return nil, errors.New("incomplete stored snapshot")
		}
		if err := a.requireWorkspaceVisible(ctx, statusWorkspaceName(result.Status)); err != nil {
			return nil, err
		}
		return result, nil
	})
}

type storedMembership struct {
	member      bool
	fingerprint [32]byte
}

func readStoredMembership(
	ctx context.Context, observer queueMembershipObserver, name string, ref ir.DAGRunRef,
) (storedMembership, error) {
	return storedCall(ctx, func() (storedMembership, error) {
		member, fingerprint, err := observer.ObserveMembership(ctx, name, ref)
		return storedMembership{member: member, fingerprint: fingerprint}, err
	})
}

// GetStoredRunSnapshot implements api.StrictServerInterface.
func (a *API) GetStoredRunSnapshot(
	ctx context.Context, req openapi.GetStoredRunSnapshotRequestObject,
) (openapi.GetStoredRunSnapshotResponseObject, error) {
	if !validStoredID(req.Name) || !validStoredRunID(req.DagRunId) {
		return openapi.GetStoredRunSnapshotdefaultJSONResponse{
			StatusCode: http.StatusBadRequest,
			Body:       openapi.Error{Code: openapi.ErrorCodeBadRequest, Message: "invalid exact run"},
		}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, storedReadTimeout)
	defer cancel()
	evidence, err := a.readStoredSnapshot(ctx, ir.NewDAGRunRef(req.Name, req.DagRunId))
	if err != nil {
		if _, ok := errors.AsType[*Error](err); ok {
			return nil, err
		}
		return snapshotFailure(ctx), nil
	}
	result, err := buildStoredResponse(ctx, evidence)
	if err != nil {
		return snapshotFailure(ctx), nil
	}
	return openapi.GetStoredRunSnapshot200JSONResponse(*result), nil
}

func buildStoredResponse(
	ctx context.Context, evidence *persis.StoredRunEvidence,
) (*openapi.StoredRunSnapshot, error) {
	selected, err := selectStoredNodes(evidence.Nodes)
	if err != nil {
		return nil, err
	}
	status := evidence.Status
	if !validStoredTime(status.StartedAt) {
		return nil, errors.New("invalid stored time")
	}
	result := &openapi.StoredRunSnapshot{
		Name: status.Name, DagRunId: status.DAGRunID, AttemptId: status.AttemptID,
		Status: int(status.Status), StatusLabel: status.Status.String(), Nodes: selected,
	}
	setStoredOptionalFields(result, status)
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded)+1 > storedResponseLimit || ctx.Err() != nil {
		return nil, errors.New("incomplete stored snapshot")
	}
	return result, nil
}

func setStoredOptionalFields(result *openapi.StoredRunSnapshot, status *ir.DAGRunStatus) {
	if status.StartedAt != "" && status.StartedAt != "-" {
		result.StartedAt = &status.StartedAt
	}
	if status.WorkerID != "" {
		result.WorkerId = &status.WorkerID
	}
}

func selectStoredNodes(data []byte) ([]openapi.StoredRunNode, error) {
	var nodes []map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&nodes) != nil || nodes == nil || len(nodes) > 128 {
		return nil, errors.New("invalid stored nodes")
	}
	projected, err := projectStoredNodes(nodes)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(projected)
	if err != nil {
		return nil, err
	}
	var selected []openapi.StoredRunNode
	if err := json.Unmarshal(raw, &selected); err != nil {
		return nil, err
	}
	return selected, nil
}

// GetStoredQueueMembership implements api.StrictServerInterface.
func (a *API) GetStoredQueueMembership(
	ctx context.Context, req openapi.GetStoredQueueMembershipRequestObject,
) (openapi.GetStoredQueueMembershipResponseObject, error) {
	if !validStoredID(req.Name) || !validStoredID(req.Params.DagName) ||
		!validStoredRunID(req.Params.DagRunId) {
		return openapi.GetStoredQueueMembershipdefaultJSONResponse{
			StatusCode: http.StatusBadRequest,
			Body: openapi.Error{
				Code: openapi.ErrorCodeBadRequest, Message: "invalid exact queue or run",
			},
		}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, storedReadTimeout)
	defer cancel()
	ref := ir.NewDAGRunRef(req.Params.DagName, req.Params.DagRunId)
	member, err := a.observeCoherentMembership(ctx, req.Name, ref)
	if err != nil {
		return queueReadFailure(ctx, err)
	}
	return openapi.GetStoredQueueMembership200JSONResponse{
		Queue: req.Name, DagName: ref.Name, DagRunId: ref.ID, Member: member,
	}, nil
}

func (a *API) observeCoherentMembership(
	ctx context.Context, name string, ref ir.DAGRunRef,
) (bool, error) {
	before, err := a.readStoredSnapshot(ctx, ref)
	if err != nil {
		return false, err
	}
	observer, ok := a.queueStore.(queueMembershipObserver)
	if !ok {
		return false, errors.New("unsupported queue store")
	}
	member, err := readStoredMembership(ctx, observer, name, ref)
	if err != nil {
		return false, err
	}
	after, err := a.readStoredSnapshot(ctx, ref)
	if err != nil {
		return false, err
	}
	confirmed, err := readStoredMembership(ctx, observer, name, ref)
	if err != nil || confirmed != member {
		return false, errors.New("queue changed during observation")
	}
	if !coherentStoredMembership(ctx, before, after, member.member) {
		return false, errors.New("queue or run transition")
	}
	return member.member, nil
}

func coherentStoredMembership(
	ctx context.Context, before, after *persis.StoredRunEvidence, member bool,
) bool {
	if ctx.Err() != nil || !reflect.DeepEqual(before, after) {
		return false
	}
	return member == (after.Status.Status == ir.Queued)
}

func queueReadFailure(
	ctx context.Context, err error,
) (openapi.GetStoredQueueMembershipResponseObject, error) {
	if _, ok := errors.AsType[*Error](err); ok {
		return nil, err
	}
	status, body := storedFailure(ctx)
	return openapi.GetStoredQueueMembershipdefaultJSONResponse{StatusCode: status, Body: body}, nil
}

func validStoredTime(value string) bool {
	if value == "" || value == "-" {
		return true
	}
	_, err := time.Parse(time.RFC3339Nano, value)
	return err == nil
}

func projectStoredNodes(nodes []map[string]any) ([]map[string]any, error) {
	result := make([]map[string]any, 0, len(nodes))
	for _, node := range nodes {
		selected, err := projectStoredNode(node)
		if err != nil {
			return nil, err
		}
		result = append(result, selected)
	}
	return result, nil
}

func projectStoredNode(node map[string]any) (map[string]any, error) {
	if node == nil {
		return nil, errors.New("invalid node")
	}
	step, ok := node["step"].(map[string]any)
	if !ok {
		return nil, errors.New("invalid step")
	}
	projected, err := copyGraphFields(node, []string{"startedAt", "status"})
	if err != nil {
		return nil, err
	}
	if _, ok := projected["status"]; !ok {
		return nil, errors.New("missing node status")
	}
	if stamp, exists := projected["startedAt"]; exists && !validStoredTime(stamp.(string)) {
		return nil, errors.New("invalid node time")
	}
	graph, err := projectStoredStep(step)
	if err != nil {
		return nil, err
	}
	projected["step"] = graph
	return projected, nil
}

func projectStoredStep(step map[string]any) (map[string]any, error) {
	graph, err := copyGraphFields(step, []string{"id", "name", "depends"})
	if err != nil {
		return nil, err
	}
	if _, ok := graph["name"]; !ok {
		return nil, errors.New("missing step name")
	}
	for _, field := range []string{"commands", "outputs", "preconditions"} {
		value, exists := step[field]
		if !exists {
			continue
		}
		selected, err := projectGraphList(field, value)
		if err != nil {
			return nil, err
		}
		graph[field] = selected
	}
	return graph, nil
}

func projectGraphList(field string, value any) ([]map[string]any, error) {
	list, ok := value.([]any)
	if !ok {
		return nil, errors.New("invalid step graph")
	}
	selected := make([]map[string]any, 0, len(list))
	for _, item := range list {
		object, ok := item.(map[string]any)
		if !ok {
			return nil, errors.New("invalid step graph")
		}
		result, err := projectGraphObject(field, object)
		if err != nil {
			return nil, err
		}
		selected = append(selected, result)
	}
	return selected, nil
}

func copyGraphFields(object map[string]any, keys []string) (map[string]any, error) {
	result := make(map[string]any, len(keys))
	for _, key := range keys {
		value, exists := object[key]
		if !exists {
			continue
		}
		if !validGraphValue(key, value) {
			return nil, errors.New("invalid graph field")
		}
		result[key] = value
	}
	return result, nil
}

func projectGraphObject(
	field string, object map[string]any,
) (map[string]any, error) {
	keys, required, err := graphFieldNames(field, object)
	if err != nil {
		return nil, err
	}
	result, err := copyGraphFields(object, keys)
	if err != nil {
		return nil, err
	}
	if required != "" {
		if _, ok := result[required]; !ok {
			return nil, errors.New("missing graph field")
		}
	}
	return result, nil
}

func graphFieldNames(field string, object map[string]any) ([]string, string, error) {
	switch field {
	case "commands":
		return []string{"command", "args"}, "command", nil
	case "outputs":
		if source, exists := object["source"]; exists && source != "" {
			return nil, "", errors.New("unsupported output source")
		}
		return []string{"name", "type", "path"}, "name", nil
	case "preconditions":
		return []string{"condition", "eval", "expected", "expectedAny", "negate", "error"}, "", nil
	default:
		return nil, "", errors.New("invalid graph field")
	}
}

func validGraphValue(key string, value any) bool {
	switch key {
	case "status":
		number, ok := value.(json.Number)
		if !ok {
			return false
		}
		status, err := number.Int64()
		return err == nil && status >= 0 && status <= int64(ir.NodeRetrying)
	case "depends", "args", "expectedAny":
		return isStringArray(value)
	case "negate":
		_, ok := value.(bool)
		return ok
	default:
		_, ok := value.(string)
		return ok
	}
}

func isStringArray(value any) bool {
	values, ok := value.([]any)
	if !ok {
		return false
	}
	for _, item := range values {
		if _, ok := item.(string); !ok {
			return false
		}
	}
	return true
}

// storedObservationQueryGuard rejects unsupported routing before remote proxying.

func storedObservationQueryGuard(base string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			route := storedEvidenceRoute(r.URL.Path, base)
			if r.Method != http.MethodGet || route == "" {
				next.ServeHTTP(w, r)
				return
			}
			if !validStoredQuery(route, r.URL.RawQuery) {
				WriteErrorResponse(w, &Error{
					Code: openapi.ErrorCodeBadRequest, HTTPStatus: http.StatusBadRequest,
					Message: "invalid stored evidence query",
				})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func storedEvidenceRoute(path, base string) string {
	path = strings.TrimPrefix(path, strings.TrimSuffix(base, "/"))
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 4 && parts[0] == "dag-runs" && parts[3] == "stored-snapshot" {
		return "detail"
	}
	if len(parts) == 3 && parts[0] == "queues" && parts[2] == "membership" {
		return "membership"
	}
	return ""
}

func validStoredQuery(route, raw string) bool {
	query, err := url.ParseQuery(raw)
	if err != nil {
		return false
	}
	if route == "detail" {
		return len(query) == 0
	}
	if route != "membership" || len(query) != 2 {
		return false
	}
	return oneStoredQueryValue(query, "dagName") && oneStoredQueryValue(query, "dagRunId")
}

func oneStoredQueryValue(query url.Values, name string) bool {
	return len(query[name]) == 1 && query.Get(name) != ""
}
