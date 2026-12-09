package store

import (
	"bytes"
	"encoding/json"
)

// decodeJSON 以 UseNumber 解析，避免大整数丢精度。
func decodeJSON(raw string) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	return m, nil
}

// decodeJSONArray 用于 PostgreSQL 的 EXPLAIN 输出（顶层是数组）。
func decodeJSONArray(raw string) ([]any, error) {
	dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.UseNumber()
	var arr []any
	if err := dec.Decode(&arr); err != nil {
		return nil, err
	}
	return arr, nil
}
