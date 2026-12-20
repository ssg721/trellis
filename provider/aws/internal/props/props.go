// Package props reads and writes a resource's properties as JSON.
package props

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Encode writes JSON as it is: no <, > or & escaped.
func Encode(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(err) // only maps, lists and plain values get here
	}
	return strings.TrimSpace(b.String())
}

// Decode reads what AWS returned. Numbers stay as they were written.
func Decode(s string) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	out := map[string]any{}
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("read the resource AWS returned: %w", err)
	}
	return out, nil
}

// Into reads properties into a struct. A key the struct doesn't have is an
// error, so a misspelt one is never ignored.
func Into(properties map[string]any, into any) error {
	dec := json.NewDecoder(strings.NewReader(Encode(properties)))
	dec.DisallowUnknownFields()
	return dec.Decode(into)
}

// Text is a plain value as text.
func Text(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	case json.Number:
		return v.String()
	}
	return fmt.Sprint(v)
}
