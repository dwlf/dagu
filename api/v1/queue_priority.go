// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"fmt"
)

// UnmarshalJSON rejects any supplied priority other than "high" or "low",
// including null, so the request fails before a run is created. An omitted
// field never reaches this method and stays empty, which callers treat as low.
func (p *QueuePriority) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err != nil || string(data) == "null" {
		return fmt.Errorf("queue priority must be the string high or low, got %s", data)
	}
	priority := QueuePriority(value)
	if !priority.Valid() {
		return fmt.Errorf("invalid queue priority %q: use high or low", value)
	}
	*p = priority
	return nil
}
