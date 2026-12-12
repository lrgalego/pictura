package pipeline

import (
	"bytes"
	"encoding/json"
	"sort"
)

// schemaKeys is the order a schema's own keys are written in.
var schemaKeys = map[string]int{"type": 1, "description": 2, "properties": 3, "items": 4, "minItems": 5, "maxItems": 6, "required": 7, "additionalProperties": 8}

// OrderedSchema writes a schema with every object's properties in the
// order its required list names them, where encoding/json would sort them
// by name. A host that enforces a schema has the model write the fields in
// the schema's order, so the order is part of the prompt: a panel plans
// who speaks before it writes the balloons.
func OrderedSchema(schema map[string]any) json.RawMessage {
	var b bytes.Buffer
	writeSchema(&b, schema)
	return b.Bytes()
}

func writeSchema(b *bytes.Buffer, schema map[string]any) {
	keys := make([]string, 0, len(schema))
	for k := range schema {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return ranked(schemaKeys, keys[i], keys[j]) })
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		writeJSON(b, k)
		b.WriteByte(':')
		switch v := schema[k].(type) {
		case map[string]any:
			if k == "properties" {
				writeProperties(b, v, schema["required"])
			} else {
				writeSchema(b, v)
			}
		default:
			writeJSON(b, v)
		}
	}
	b.WriteByte('}')
}

// writeProperties writes an object's properties, the required ones first
// and in that order.
func writeProperties(b *bytes.Buffer, props map[string]any, required any) {
	order := map[string]int{}
	switch names := required.(type) {
	case []string:
		for i, n := range names {
			order[n] = i + 1
		}
	case []any:
		for i, n := range names {
			if s, ok := n.(string); ok {
				order[s] = i + 1
			}
		}
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return ranked(order, keys[i], keys[j]) })
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		writeJSON(b, k)
		b.WriteByte(':')
		if p, ok := props[k].(map[string]any); ok {
			writeSchema(b, p)
		} else {
			writeJSON(b, props[k])
		}
	}
	b.WriteByte('}')
}

// ranked sorts the keys with a rank ahead of the others, by rank; the
// others by name.
func ranked(rank map[string]int, a, b string) bool {
	ra, rb := rank[a], rank[b]
	switch {
	case ra != 0 && rb != 0:
		return ra < rb
	case ra != 0 || rb != 0:
		return ra != 0
	}
	return a < b
}

func writeJSON(b *bytes.Buffer, v any) {
	raw, _ := json.Marshal(v)
	b.Write(raw)
}
