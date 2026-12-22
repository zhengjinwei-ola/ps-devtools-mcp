package testdeploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

type inventoryRule struct {
	Service         string   `json:"service"`
	Exact           []string `json:"exact"`
	Prefixes        []string `json:"prefixes"`
	ExpectedStopped []string `json:"expected_stopped"`
	LogSources      []string `json:"log_sources"`
}

type Inventory struct {
	rules []inventoryRule
}

type InventoryProcess struct {
	ProcessStatus
	Group    string `json:"group,omitempty"`
	Expected string `json:"expected,omitempty"`
}

type InventoryStatus struct {
	Service    string
	Processes  []InventoryProcess
	LogSources []string
	Quality    string
	Error      error
}

// NewInventory loads private display rules. An unset configuration uses legacy Web status.
func NewInventory(raw string, approvedLogs []string) (*Inventory, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	inventory := &Inventory{}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&inventory.rules) != nil || decoder.Decode(new(any)) != io.EOF ||
		len(inventory.rules) == 0 || len(inventory.rules) > statusProcessLimit {
		return nil, errors.New("invalid service inventory configuration")
	}
	type matcher struct {
		value  string
		prefix bool
	}
	var matchers []matcher
	services := make(map[string]bool)
	for i, rule := range inventory.rules {
		if !regexpSupervisorName.MatchString(rule.Service) || strings.Contains(rule.Service, ":") ||
			services[rule.Service] || len(rule.Exact)+len(rule.Prefixes) == 0 {
			return nil, fmt.Errorf("invalid or duplicate inventory service at entry %d", i+1)
		}
		services[rule.Service] = true
		for _, prefix := range []bool{false, true} {
			values := rule.Exact
			if prefix {
				values = rule.Prefixes
			}
			for _, value := range values {
				if !regexpSupervisorName.MatchString(value) || len(value) > 128 ||
					(prefix && (!strings.HasSuffix(value, ".") || !strings.ContainsAny(value[:len(value)-1], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"))) ||
					!rule.ownsLegacyName(value, prefix) || len(matchers) >= statusProcessLimit {
					return nil, fmt.Errorf("invalid inventory matcher at entry %d", i+1)
				}
				for _, previous := range matchers {
					if value == previous.value || previous.prefix && strings.HasPrefix(value, previous.value) ||
						prefix && strings.HasPrefix(previous.value, value) {
						return nil, fmt.Errorf("overlapping inventory matcher at entry %d", i+1)
					}
				}
				matchers = append(matchers, matcher{value, prefix})
			}
		}
		for _, name := range rule.ExpectedStopped {
			if !regexpSupervisorName.MatchString(name) || !rule.matches(name) {
				return nil, fmt.Errorf("inventory expected stop outside rule at entry %d", i+1)
			}
		}
		for _, source := range rule.LogSources {
			if !slices.Contains(approvedLogs, source) {
				return nil, fmt.Errorf("unapproved inventory log source at entry %d", i+1)
			}
		}
	}
	return inventory, nil
}

func (r inventoryRule) ownsLegacyName(name string, prefix bool) bool {
	if validateService(r.Service) != nil {
		return true
	}
	if !prefix {
		if r.Service == "oversea-server" {
			name, _, _ = strings.Cut(name, ":")
		}
		return legacyProcessAllowed(r.Service, name)
	}
	switch r.Service {
	case "psl-be-room":
		return strings.HasPrefix(name, "room.")
	case "psl-be-partystar":
		return strings.HasPrefix(name, "go.ps_cmd.")
	case "oversea-server":
		return strings.HasPrefix(name, "xs.")
	}
	return false
}

func (r inventoryRule) matches(name string) bool {
	if validateService(r.Service) == nil && !r.ownsLegacyName(name, false) {
		return false
	}
	return slices.Contains(r.Exact, name) || slices.ContainsFunc(r.Prefixes, func(prefix string) bool {
		return strings.HasPrefix(name, prefix)
	})
}

func (i *Inventory) Status(ctx context.Context) []InventoryStatus {
	return i.read(ctx, supervisorStatusPath)
}

func (i *Inventory) read(ctx context.Context, path string) []InventoryStatus {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	results := make([]InventoryStatus, len(i.rules))
	expected := make(map[string]bool)
	for index, rule := range i.rules {
		results[index] = InventoryStatus{
			Service: rule.Service, Processes: []InventoryProcess{}, LogSources: slices.Clone(rule.LogSources),
		}
		for _, name := range rule.Exact {
			expected[name] = true
		}
		for _, name := range rule.ExpectedStopped {
			expected[name] = true
		}
	}
	owner := func(name string) int {
		return slices.IndexFunc(i.rules, func(rule inventoryRule) bool { return rule.matches(name) })
	}
	out, code := runStatusQuery(ctx, path, "status")
	status, err := parseCollectedStatus(out, code, expected, false, true, func(name string) bool {
		return owner(name) >= 0
	}, false)
	for _, row := range status.Processes {
		index := owner(row.Process)
		rule := i.rules[index]
		expectedState := "running"
		if slices.Contains(rule.ExpectedStopped, row.Process) {
			expectedState = "stopped"
		}
		results[index].Processes = append(results[index].Processes, InventoryProcess{
			ProcessStatus: row, Group: processGroup(row.Process), Expected: expectedState,
		})
	}
	for index := range results {
		item := &results[index]
		item.Quality = status.Quality
		item.Error = err
		if len(item.Processes) == 0 {
			item.Error = errStatusUnavailable
		}
	}
	return results
}

func processGroup(name string) string {
	if _, member, grouped := strings.Cut(name, ":"); grouped {
		name = member
	}
	name = strings.TrimPrefix(name, "go.ps_")
	parts := strings.Split(name, ".")
	for _, part := range parts {
		switch part {
		case "cmd", "http", "rpc":
			return part
		}
	}
	return "other"
}
