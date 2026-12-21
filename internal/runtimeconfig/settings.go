package runtimeconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"

	"github.com/olaola-chat/ps-devtools-mcp/internal/preflightranges"
)

const (
	MaxRedisItems            = 500
	MaxReadOnlyAPITimeoutSec = 12
	MinReadOnlyAPIMaxKB      = 16
	MaxReadOnlyAPIMaxKB      = 2048
)

var errInvalidSettings = errors.New("invalid runtime settings")

type Settings struct {
	RedisMaxItems         int                     `json:"redis_max_items"`
	ReadOnlyAPITimeoutSec int                     `json:"readonly_api_timeout_sec"`
	ReadOnlyAPIMaxKB      int                     `json:"readonly_api_max_kb"`
	DisabledTools         []string                `json:"disabled_tools"`
	TestBotRanges         []preflightranges.Range `json:"testbot_ranges"`
}

func BaselineSettings() Settings {
	return Settings{
		RedisMaxItems:         MaxRedisItems,
		ReadOnlyAPITimeoutSec: MaxReadOnlyAPITimeoutSec,
		ReadOnlyAPIMaxKB:      MaxReadOnlyAPIMaxKB,
		DisabledTools:         []string{},
	}
}

// ParseSettings fills omitted fields from the startup baseline and validates an explicit override.
func ParseSettings(raw []byte, tools []string) (Settings, error) {
	settings := BaselineSettings()
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return settings, nil
	}
	var fields struct {
		RedisMaxItems         json.RawMessage `json:"redis_max_items"`
		ReadOnlyAPITimeoutSec json.RawMessage `json:"readonly_api_timeout_sec"`
		ReadOnlyAPIMaxKB      json.RawMessage `json:"readonly_api_max_kb"`
		DisabledTools         []string        `json:"disabled_tools"`
		TestBotRanges         json.RawMessage `json:"testbot_ranges"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if !json.Valid(raw) || dec.Decode(&fields) != nil {
		return Settings{}, errInvalidSettings
	}
	for _, field := range []struct {
		raw    json.RawMessage
		target *int
	}{
		{fields.RedisMaxItems, &settings.RedisMaxItems},
		{fields.ReadOnlyAPITimeoutSec, &settings.ReadOnlyAPITimeoutSec},
		{fields.ReadOnlyAPIMaxKB, &settings.ReadOnlyAPIMaxKB},
	} {
		if len(field.raw) != 0 {
			// A present numeric field must be an integer, including on legacy rows.
			*field.target = 0
			if err := json.Unmarshal(field.raw, field.target); err != nil {
				return Settings{}, errInvalidSettings
			}
		}
	}
	if fields.DisabledTools != nil {
		settings.DisabledTools = fields.DisabledTools
	}
	if rawRanges := bytes.TrimSpace(fields.TestBotRanges); len(rawRanges) != 0 && !bytes.Equal(rawRanges, []byte("null")) {
		var entries []json.RawMessage
		if err := json.Unmarshal(rawRanges, &entries); err != nil {
			return Settings{}, errInvalidSettings
		}
		if len(entries) == 0 {
			settings.TestBotRanges = []preflightranges.Range{}
		} else {
			ranges, err := preflightranges.Parse(string(rawRanges))
			if err != nil {
				return Settings{}, errInvalidSettings
			}
			settings.TestBotRanges = ranges
		}
	}
	for _, name := range settings.DisabledTools {
		if name == "get_mcp_info" || !slices.Contains(tools, name) {
			return Settings{}, errInvalidSettings
		}
	}
	slices.Sort(settings.DisabledTools)
	settings.DisabledTools = slices.Compact(settings.DisabledTools)
	if !settings.valid() {
		return Settings{}, errInvalidSettings
	}
	return settings, nil
}

func (s Settings) valid() bool {
	return s.RedisMaxItems >= 1 && s.RedisMaxItems <= MaxRedisItems &&
		s.ReadOnlyAPITimeoutSec >= 1 && s.ReadOnlyAPITimeoutSec <= MaxReadOnlyAPITimeoutSec &&
		s.ReadOnlyAPIMaxKB >= MinReadOnlyAPIMaxKB && s.ReadOnlyAPIMaxKB <= MaxReadOnlyAPIMaxKB
}

func (s Settings) clone() Settings {
	s.DisabledTools = slices.Clone(s.DisabledTools)
	s.TestBotRanges = slices.Clone(s.TestBotRanges)
	return s
}
