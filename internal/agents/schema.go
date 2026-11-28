package agents

import (
	"encoding/json"
	"fmt"
)

// schemaNode is the subset of JSON Schema the prompts use.
type schemaNode struct {
	Type                 string                 `json:"type"`
	AdditionalProperties *bool                  `json:"additionalProperties"`
	Enum                 []any                  `json:"enum"`
	Properties           map[string]*schemaNode `json:"properties"`
	Required             []string               `json:"required"`
	Items                *schemaNode            `json:"items"`
}

// ValidateAnswer checks an agent's answer against the task schema: types,
// required properties and enums. A syntactically valid but empty or
// mistyped answer (for example "{}" for a review) is rejected so the pool
// falls back to the next agent instead of reading zero values as a verdict.
func ValidateAnswer(schema []byte, answer json.RawMessage) error {
	var root schemaNode
	if err := json.Unmarshal(schema, &root); err != nil {
		return fmt.Errorf("invalid schema: %w", err)
	}
	var v any
	if err := json.Unmarshal(answer, &v); err != nil {
		return err
	}
	return validateNode(&root, v, "answer")
}

func validateNode(s *schemaNode, v any, path string) error {
	if s == nil {
		return nil
	}
	switch s.Type {
	case "object":
		obj, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: want an object", path)
		}
		for _, r := range s.Required {
			if _, ok := obj[r]; !ok {
				return fmt.Errorf("%s.%s: missing", path, r)
			}
		}
		// Undeclared keys are rejected, so a case-variant duplicate such as
		// "Findings" cannot override the validated value when decoded.
		if s.AdditionalProperties != nil && !*s.AdditionalProperties {
			for k := range obj {
				if _, ok := s.Properties[k]; !ok {
					return fmt.Errorf("%s.%s: unexpected property", path, k)
				}
			}
		}
		for k, sub := range s.Properties {
			if val, ok := obj[k]; ok {
				if err := validateNode(sub, val, path+"."+k); err != nil {
					return err
				}
			}
		}
	case "array":
		arr, ok := v.([]any)
		if !ok {
			return fmt.Errorf("%s: want an array", path)
		}
		for i, item := range arr {
			if err := validateNode(s.Items, item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case "string":
		if _, ok := v.(string); !ok {
			return fmt.Errorf("%s: want a string", path)
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("%s: want a boolean", path)
		}
	case "integer":
		f, ok := v.(float64)
		if !ok || f != float64(int64(f)) {
			return fmt.Errorf("%s: want an integer", path)
		}
	}
	if len(s.Enum) > 0 {
		for _, e := range s.Enum {
			if e == v {
				return nil
			}
		}
		return fmt.Errorf("%s: %v is not one of %v", path, v, s.Enum)
	}
	return nil
}
