// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// ValidateEvidenceJSON rejects duplicate keys and excessive nesting in stored evidence.
func ValidateEvidenceJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := readEvidenceValue(decoder, 0); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("invalid evidence JSON")
	}
	return nil
}

func readEvidenceValue(decoder *json.Decoder, depth int) error {
	if depth > 64 {
		return errors.New("evidence JSON nesting limit")
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		return readEvidenceObject(decoder, depth)
	case '[':
		return readEvidenceArray(decoder, depth)
	default:
		return errors.New("invalid evidence value")
	}
}

func readEvidenceObject(decoder *json.Decoder, depth int) error {
	keys := make(map[string]struct{})
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		key, ok := token.(string)
		if !ok {
			return errors.New("invalid evidence object")
		}
		if _, duplicate := keys[key]; duplicate {
			return errors.New("duplicate evidence key")
		}
		keys[key] = struct{}{}
		if err := readEvidenceValue(decoder, depth+1); err != nil {
			return err
		}
	}
	token, err := decoder.Token()
	if err != nil || token != json.Delim('}') {
		return errors.New("invalid evidence object")
	}
	return nil
}

func readEvidenceArray(decoder *json.Decoder, depth int) error {
	for decoder.More() {
		if err := readEvidenceValue(decoder, depth+1); err != nil {
			return err
		}
	}
	token, err := decoder.Token()
	if err != nil || token != json.Delim(']') {
		return errors.New("invalid evidence array")
	}
	return nil
}
