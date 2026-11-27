package testbot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	preflightSuffixDigits = 2
	maxPreflightSuffix    = 99
	maxPreflightScope     = 100
)

// PreflightRange authorizes the inclusive From–To interval of two-digit suffixes under Prefix.
type PreflightRange struct {
	Prefix string `json:"prefix"`
	From   int    `json:"from"`
	To     int    `json:"to"`
}

// ParsePreflightRanges decodes and validates the operator's reserved scope without echoing it in errors.
func ParsePreflightRanges(raw string) ([]PreflightRange, error) {
	var entries []json.RawMessage
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return nil, errors.New("TestBot preflight ranges must be a JSON array of range objects")
	}
	if err := validatePreflightRangeCount(len(entries)); err != nil {
		return nil, err
	}
	ranges := make([]PreflightRange, 0, len(entries))
	for i, entry := range entries {
		r, ok := decodePreflightRange(entry)
		if !ok {
			return nil, fmt.Errorf("TestBot preflight range %d must have exactly one non-null prefix, from and to", i+1)
		}
		ranges = append(ranges, r)
	}
	if err := validatePreflightRanges(ranges); err != nil {
		return nil, err
	}
	return ranges, nil
}

func decodePreflightRange(raw json.RawMessage) (PreflightRange, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return PreflightRange{}, false
	}
	var prefix *string
	var from, to *int
	fields := map[string]any{"prefix": &prefix, "from": &from, "to": &to}
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		target, known := fields[key]
		if err != nil || !ok || !known || dec.Decode(target) != nil {
			return PreflightRange{}, false
		}
		delete(fields, key) // A repeated key must not silently override an authorization bound.
	}
	// json.Unmarshal already validated the structure of each raw entry.
	if prefix == nil || from == nil || to == nil {
		return PreflightRange{}, false
	}
	return PreflightRange{Prefix: *prefix, From: *from, To: *to}, true
}

func validatePreflightRangeCount(count int) error {
	if count == 0 || count > maxPreflightScope {
		return fmt.Errorf("TestBot preflight requires 1 to %d reserved ranges", maxPreflightScope)
	}
	return nil
}

func validatePreflightRanges(ranges []PreflightRange) error {
	if err := validatePreflightRangeCount(len(ranges)); err != nil {
		return err
	}
	total := 0
	for i, r := range ranges {
		if !digits(r.Prefix, 6-preflightSuffixDigits, 15-preflightSuffixDigits) || r.Prefix[0] == '0' {
			return fmt.Errorf("TestBot preflight range %d has an invalid prefix", i+1)
		}
		if r.From < 0 || r.From > r.To || r.To > maxPreflightSuffix {
			return fmt.Errorf("TestBot preflight range %d must have 0 <= from <= to <= %d", i+1, maxPreflightSuffix)
		}
		for j, previous := range ranges[:i] {
			if previous.Prefix == r.Prefix && previous.From <= r.To && r.From <= previous.To {
				return fmt.Errorf("TestBot preflight ranges %d and %d overlap", j+1, i+1)
			}
		}
		total += r.To - r.From + 1
		if total > maxPreflightScope {
			return fmt.Errorf("TestBot preflight scope exceeds %d reserved numbers", maxPreflightScope)
		}
	}
	return nil
}

// contains expects a number that has already passed ASCII phone format validation.
func (r PreflightRange) contains(number string) bool {
	if len(number) != len(r.Prefix)+preflightSuffixDigits || !strings.HasPrefix(number, r.Prefix) {
		return false
	}
	suffix := number[len(r.Prefix):]
	value := int(suffix[0]-'0')*10 + int(suffix[1]-'0')
	return r.From <= value && value <= r.To
}
