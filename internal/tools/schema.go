package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"strconv"
	"unicode/utf8"
)

type schema struct {
	Type                 string            `json:"type"`
	Properties           map[string]schema `json:"properties"`
	Required             []string          `json:"required"`
	AdditionalProperties *bool             `json:"additionalProperties"`
	Items                *schema           `json:"items"`
	Enum                 []any             `json:"enum"`
	Minimum              *int64            `json:"minimum"`
	Maximum              *int64            `json:"maximum"`
	MinLength            *int              `json:"minLength"`
	MaxLength            *int              `json:"maxLength"`
	MinItems             *int              `json:"minItems"`
	MaxItems             *int              `json:"maxItems"`
	Pattern              string            `json:"pattern"`
}

func validateArgs(rawSchema, raw json.RawMessage) error {
	var s schema
	decoder := json.NewDecoder(bytes.NewReader(rawSchema))
	decoder.UseNumber()
	if err := decoder.Decode(&s); err != nil {
		return fmt.Errorf("invalid schema: %w", err)
	}
	decoder = json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return fmt.Errorf("unexpected data after JSON object")
	}
	if s.Type != "object" {
		return fmt.Errorf("schema root must be an object")
	}
	return s.validate(value, "arguments")
}

func (s schema) validate(value any, field string) error {
	switch s.Type {
	case "object":
		obj, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("%s must be an object", field)
		}
		for _, required := range s.Required {
			if _, exists := obj[required]; !exists {
				return fmt.Errorf("%s.%s is required", field, required)
			}
		}
		for key, v := range obj {
			child, exists := s.Properties[key]
			if !exists {
				if s.AdditionalProperties == nil || !*s.AdditionalProperties {
					return fmt.Errorf("%s.%s is unknown", field, key)
				}
				continue
			}
			if err := child.validate(v, field+"."+key); err != nil {
				return err
			}
		}
	case "array":
		items, ok := value.([]any)
		if !ok {
			return fmt.Errorf("%s must be an array", field)
		}
		if s.MinItems != nil && len(items) < *s.MinItems || s.MaxItems != nil && len(items) > *s.MaxItems {
			return fmt.Errorf("%s has invalid length", field)
		}
		if s.Items != nil {
			for i, item := range items {
				if err := s.Items.validate(item, fmt.Sprintf("%s[%d]", field, i)); err != nil {
					return err
				}
			}
		}
	case "string":
		str, ok := value.(string)
		if !ok {
			return fmt.Errorf("%s must be a string", field)
		}
		length := utf8.RuneCountInString(str)
		if s.MinLength != nil && length < *s.MinLength || s.MaxLength != nil && length > *s.MaxLength {
			return fmt.Errorf("%s has invalid length", field)
		}
		if s.Pattern != "" {
			matched, err := regexp.MatchString(s.Pattern, str)
			if err != nil || !matched {
				return fmt.Errorf("%s has invalid format", field)
			}
		}
	case "integer":
		n, ok := value.(json.Number)
		if !ok {
			return fmt.Errorf("%s must be an integer", field)
		}
		integer, err := strconv.ParseInt(string(n), 10, 64)
		if err != nil {
			return fmt.Errorf("%s must be a 64-bit integer", field)
		}
		if s.Minimum != nil && integer < *s.Minimum || s.Maximum != nil && integer > *s.Maximum {
			return fmt.Errorf("%s is out of range", field)
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s must be a boolean", field)
		}
	default:
		return fmt.Errorf("%s has unsupported schema type %q", field, s.Type)
	}
	if len(s.Enum) > 0 {
		for _, candidate := range s.Enum {
			if enumEqual(candidate, value) {
				return nil
			}
		}
		return fmt.Errorf("%s is not an allowed value", field)
	}
	return nil
}

func enumEqual(a, b any) bool {
	an, aok := a.(json.Number)
	bn, bok := b.(json.Number)
	if aok && bok {
		ai, avalid := new(big.Int).SetString(string(an), 10)
		bi, bvalid := new(big.Int).SetString(string(bn), 10)
		return avalid && bvalid && ai.Cmp(bi) == 0
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}
