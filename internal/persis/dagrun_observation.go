// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// StoredRunEvidence carries a persisted status and its original node graph.
type StoredRunEvidence struct {
	Status *ir.DAGRunStatus
	Nodes  json.RawMessage
}

type storedStatusObserver interface {
	ObserveStoredStatus(context.Context, ir.DAGRunRef) (*StoredRunEvidence, error)
}

// ObserveStoredStatus reads persisted evidence without lifecycle repair.
func (r *DAGRunRepository) ObserveStoredStatus(
	ctx context.Context, ref ir.DAGRunRef,
) (*StoredRunEvidence, error) {
	observer, ok := r.store.(storedStatusObserver)
	if !ok {
		return nil, errors.New("stored snapshot unavailable")
	}
	return observer.ObserveStoredStatus(ctx, ref)
}
