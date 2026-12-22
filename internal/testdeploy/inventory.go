package testdeploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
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
	supPath := resolveSupervisorctlPath()
	if supPath == "" {
		supPath = supervisorStatusPath
	}
	return i.read(ctx, supPath)
}

type AutoDiscovery struct {
	approvedLogs []string
}

// NewAutoDiscovery builds a read-only Supervisor directory that automatically
// groups all supervised host processes by logical service in a single query.
func NewAutoDiscovery(approvedLogs []string) *AutoDiscovery {
	return &AutoDiscovery{approvedLogs: slices.Clone(approvedLogs)}
}

func (a *AutoDiscovery) Status(ctx context.Context) ([]InventoryStatus, bool) {
	if a == nil {
		return nil, false
	}
	supPath := resolveSupervisorctlPath()
	if supPath == "" {
		return nil, false
	}
	return a.read(ctx, supPath)
}

func (a *AutoDiscovery) read(ctx context.Context, path string) ([]InventoryStatus, bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, code := runStatusQuery(ctx, path, "status")
	status, err := parseCollectedStatus(out, code, nil, false, true, func(string) bool { return true }, false)
	if err != nil || len(status.Processes) == 0 {
		return nil, false
	}
	approvedSet := make(map[string]bool, len(a.approvedLogs))
	for _, src := range a.approvedLogs {
		approvedSet[src] = true
	}
	byService := make(map[string]*InventoryStatus)
	logSets := make(map[string]map[string]bool)
	for _, row := range status.Processes {
		svc := classifySupervisorService(row.Process)
		entry := byService[svc]
		if entry == nil {
			entry = &InventoryStatus{
				Service:   svc,
				Processes: []InventoryProcess{},
				Quality:   status.Quality,
			}
			byService[svc] = entry
			logSets[svc] = make(map[string]bool)
		}
		entry.Processes = append(entry.Processes, InventoryProcess{
			ProcessStatus: row,
			Group:         processGroup(row.Process),
			Expected:      "running",
		})
		base, _, _ := strings.Cut(row.Process, ":")
		if approvedSet[row.Process] {
			logSets[svc][row.Process] = true
		}
		if approvedSet[base] {
			logSets[svc][base] = true
		}
	}
	results := make([]InventoryStatus, 0, len(byService))
	for svc, entry := range byService {
		if len(logSets[svc]) > 0 {
			sources := make([]string, 0, len(logSets[svc]))
			for src := range logSets[svc] {
				sources = append(sources, src)
			}
			sort.Strings(sources)
			entry.LogSources = sources
		}
		results = append(results, *entry)
	}
	sort.Slice(results, func(i, j int) bool {
		ri, rj := discoveredServiceRank(results[i].Service), discoveredServiceRank(results[j].Service)
		if ri != rj {
			return ri < rj
		}
		return results[i].Service < results[j].Service
	})
	return results, true
}

func classifySupervisorService(rawName string) string {
	base, _, hasGroup := strings.Cut(rawName, ":")
	switch {
	case strings.HasPrefix(base, "go.ps_"):
		return "psl-be-partystar"
	case strings.HasPrefix(base, "room."):
		return "psl-be-room"
	case strings.HasPrefix(base, "xs."):
		return "oversea-server"
	case strings.HasPrefix(base, "ps."):
		return "ps-service"
	case base == "pss_item" || strings.HasPrefix(base, "pss_") || strings.HasPrefix(base, "pss."):
		return "pss-item"
	case base == "ps-devtools-mcp":
		return "ps-devtools-mcp"
	}
	if strings.HasPrefix(base, "go.") {
		rest := strings.TrimPrefix(base, "go.")
		if idx := strings.IndexAny(rest, "._"); idx > 0 {
			return "go-" + rest[:idx]
		}
		if rest != "" {
			return "go-" + rest
		}
	}
	if prefix, rest, ok := strings.Cut(base, "."); ok && prefix != "" && rest != "" {
		return prefix
	}
	if hasGroup && base != "" {
		return base
	}
	return base
}

func discoveredServiceRank(service string) int {
	switch service {
	case "psl-be-partystar":
		return 1
	case "psl-be-room":
		return 2
	case "oversea-server":
		return 3
	case "ps-service":
		return 4
	case "pss-item":
		return 5
	case "ps-devtools-mcp":
		return 99
	default:
		return 10
	}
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
		case "cmd", "http", "rpc", "cache":
			return part
		}
	}
	return "other"
}
