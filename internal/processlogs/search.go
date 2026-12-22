package processlogs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/olaola-chat/ps-devtools-mcp/internal/redact"
)

type SearchInput struct {
	Sources []string `json:"sources" jsonschema:"One to three whitelisted source names."`
	From    string   `json:"from" jsonschema:"RFC3339 UTC window start, inclusive."`
	To      string   `json:"to" jsonschema:"RFC3339 UTC window end, exclusive."`
	Level   string   `json:"level,omitempty" jsonschema:"Optional exact level filter (INFO, WARN, ERROR, ...). Aliases like WARNING normalize."`
	Kind    string   `json:"kind,omitempty" jsonschema:"Optional match kind: keyword, uid, rid or trace."`
	Value   string   `json:"value,omitempty" jsonschema:"Match value for the selected kind; required unless level is set."`
	Limit   int      `json:"limit,omitempty" jsonschema:"Maximum items; zero uses 100, capped at 200."`
}

type SearchItem struct {
	Source string     `json:"source"`
	At     *time.Time `json:"at,omitempty"`
	Level  string     `json:"level,omitempty"`
	Text   string     `json:"text"`
}

type ErrorGroup struct {
	Signature string `json:"signature"`
	Count     int    `json:"count"`
	Example   string `json:"example"`
}

type SearchOutput struct {
	Items        []SearchItem      `json:"items"`
	SourceErrors map[string]string `json:"source_errors,omitempty"`
	ScannedBytes int64             `json:"scanned_bytes"`
	Truncated    bool              `json:"truncated"`
	LevelCounts  map[string]int    `json:"level_counts"`
	ErrorGroups  []ErrorGroup      `json:"error_groups,omitempty"`
}

var (
	uidPattern   = regexp.MustCompile(`(?i)\b(?:uid|user[_-]?id)[=:]\s*([A-Za-z0-9_-]{1,32})`)
	ridPattern   = regexp.MustCompile(`(?i)\b(?:rid|request[_-]?id)[=:]\s*([A-Za-z0-9_-]{1,64})`)
	tracePattern = regexp.MustCompile(`(?i)\b(?:trace[_-]?id|trace)[=:]\s*([A-Za-z0-9_-]{1,64})`)
	ipPattern    = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b`)
	hexIdPattern = regexp.MustCompile(`(?i)\b[0-9a-f]{16,}\b`)
)

// redactNumbers masks IP addresses and long hex identifiers inside matched
// lines so copied search output cannot carry hosts or trace ids.
func redactNumbers(text string) string {
	text = ipPattern.ReplaceAllString(text, "[IP]")
	return hexIdPattern.ReplaceAllString(text, "[ID]")
}

func matchKind(line LogLine, kind, value string) bool {
	switch kind {
	case "", "keyword":
		return strings.Contains(strings.ToLower(line.Text), strings.ToLower(value))
	case "uid", "rid", "trace":
		pattern := map[string]*regexp.Regexp{"uid": uidPattern, "rid": ridPattern, "trace": tracePattern}[kind]
		for _, m := range pattern.FindAllStringSubmatch(line.Text, 4) {
			if strings.EqualFold(m[1], value) {
				return true
			}
		}
		return false
	}
	return false
}

func signatureFor(line LogLine) string {
	text := ipPattern.ReplaceAllString(line.Text, "[IP]")
	text = hexIdPattern.ReplaceAllString(text, "[ID]")
	words := strings.Fields(text)
	if len(words) > 8 {
		words = words[:8]
	}
	return strings.Join(words, " ")
}

func (s *Service) Search(ctx context.Context, input SearchInput) (SearchOutput, error) {
	if err := ctx.Err(); err != nil {
		return SearchOutput{}, err
	}
	if len(input.Sources) < 1 || len(input.Sources) > searchMaxSources {
		return SearchOutput{}, fmt.Errorf("sources must contain between 1 and %d allowlisted names", searchMaxSources)
	}
	from, err := time.Parse(time.RFC3339, input.From)
	if err != nil {
		return SearchOutput{}, fmt.Errorf("from must be RFC3339 UTC")
	}
	to, err := time.Parse(time.RFC3339, input.To)
	if err != nil {
		return SearchOutput{}, fmt.Errorf("to must be RFC3339 UTC")
	}
	if !from.Before(to) || to.Sub(from) > searchMaxWindow {
		return SearchOutput{}, fmt.Errorf("window must be positive and at most one hour")
	}
	if input.Kind != "" && input.Kind != "keyword" && input.Kind != "uid" && input.Kind != "rid" && input.Kind != "trace" {
		return SearchOutput{}, fmt.Errorf("kind must be keyword, uid, rid or trace")
	}
	if utf8.RuneCountInString(input.Value) > searchMaxValueRunes {
		return SearchOutput{}, fmt.Errorf("value must be at most %d characters", searchMaxValueRunes)
	}
	level := ""
	if input.Level != "" {
		level = normalizeLevel(input.Level)
		if !knownLevel(level) {
			return SearchOutput{}, fmt.Errorf("unknown level %q", input.Level)
		}
	}
	if input.Kind != "" && input.Value == "" {
		return SearchOutput{}, fmt.Errorf("value is required when kind is set")
	}
	limit := input.Limit
	if limit == 0 {
		limit = searchDefaultLimit
	}
	if limit < 1 || limit > searchMaxItems {
		return SearchOutput{}, fmt.Errorf("limit must be between 1 and %d", searchMaxItems)
	}

	deadline := time.Now().Add(searchBudget)
	out := SearchOutput{Items: []SearchItem{}, LevelCounts: map[string]int{}, SourceErrors: map[string]string{}}
	groups := map[string]*ErrorGroup{}
	for _, name := range input.Sources {
		source, ok := s.sources[strings.TrimSpace(name)]
		if !ok {
			out.SourceErrors[name] = "unknown_source"
			continue
		}
		path := newestSourceFile(source.Patterns)
		if path == "" {
			out.SourceErrors[name] = "no_active_file"
			continue
		}
		scanned, err := s.scanFile(ctx, path, name, from, to, level, input, limit, deadline, &out, groups)
		out.ScannedBytes += scanned
		if err != nil && !errors.Is(err, io.EOF) {
			out.SourceErrors[name] = "scan_failed"
		}
		if ctx.Err() != nil {
			return SearchOutput{}, ctx.Err()
		}
	}
	if len(out.Items) == 0 {
		out.Items = []SearchItem{}
	}
	for _, group := range groups {
		out.ErrorGroups = append(out.ErrorGroups, *group)
	}
	sort.Slice(out.ErrorGroups, func(i, j int) bool {
		if out.ErrorGroups[i].Count != out.ErrorGroups[j].Count {
			return out.ErrorGroups[i].Count > out.ErrorGroups[j].Count
		}
		return out.ErrorGroups[i].Signature < out.ErrorGroups[j].Signature
	})
	if len(out.ErrorGroups) > 20 {
		out.ErrorGroups = out.ErrorGroups[:20]
		out.Truncated = true
	}
	return out, nil
}

func knownLevel(level string) bool {
	switch level {
	case "TRACE", "DEBUG", "INFO", "WARN", "ERROR", "FATAL":
		return true
	}
	return false
}

// readLogicalLine reads one newline-terminated line with a hard cap so a
// newline-free span cannot allocate without bound. isLong reports whether the
// line exceeded the cap (the remainder was consumed and discarded).
func readLogicalLine(reader *bufio.Reader, maxBytes int) (line []byte, isLong bool, err error) {
	var chunks [][]byte
	total := 0
	for {
		chunk, readErr := reader.ReadSlice('\n')
		total += len(chunk)
		if total > maxBytes {
			isLong = true
			// Drain the remainder of the oversized span chunk by chunk.
			for errors.Is(readErr, bufio.ErrBufferFull) {
				chunk, readErr = reader.ReadSlice('\n')
			}
			if len(chunk) > 0 && !errors.Is(readErr, io.EOF) {
				return nil, true, readErr
			}
			return nil, true, readErr
		}
		chunks = append(chunks, chunk)
		if !errors.Is(readErr, bufio.ErrBufferFull) {
			line = make([]byte, 0, total)
			for _, c := range chunks {
				line = append(line, c...)
			}
			return line, false, readErr
		}
	}
}

func (s *Service) scanFile(
	ctx context.Context, path, source string, from, to time.Time, level string, input SearchInput, limit int,
	deadline time.Time, out *SearchOutput, groups map[string]*ErrorGroup,
) (int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	var scanned int64
	reader := bufio.NewReaderSize(file, 64<<10)
	// Structured kinds (uid/rid/trace) must not match timestamp-less lines:
	// without a parseable stamp the line cannot be placed inside the window.
	structured := input.Kind == "uid" || input.Kind == "rid" || input.Kind == "trace"
	for scanned < searchMaxPerSource {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return scanned, ctx.Err()
		}
		chunk, isLong, readErr := readLogicalLine(reader, s.maxLineBytes)
		scanned += int64(len(chunk))
		if isLong {
			out.Truncated = true
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				return scanned, readErr
			}
			if errors.Is(readErr, io.EOF) {
				break
			}
			continue
		}
		if len(chunk) == 0 {
			break
		}
		trimmed := strings.TrimRight(string(chunk), "\r\n")
		line := parseLogLine(trimmed)
		if line.At != nil {
			stamp := line.At.UTC()
			if stamp.Before(from) || !stamp.Before(to) {
				if errors.Is(readErr, io.EOF) {
					break
				}
				continue
			}
		} else if structured {
			if errors.Is(readErr, io.EOF) {
				break
			}
			continue
		}
		matched := level == "" || line.Level == level || (line.Level == "" && input.Level == "")
		if matched && input.Value != "" {
			matched = matchKind(line, input.Kind, input.Value)
		}
		if matched {
			// Same masking contract as Tail: secrets first, then IPs/hex ids.
			text := redactNumbers(redact.Text(trimmed))
			out.LevelCounts[line.LevelOr("NOLEVEL")]++
			if line.Level == "ERROR" || line.Level == "FATAL" {
				sig := signatureFor(line)
				group := groups[sig]
				if group == nil {
					groups[sig] = &ErrorGroup{Signature: sig, Count: 1, Example: text}
				} else {
					group.Count++
				}
			}
			if len(out.Items) < limit {
				out.Items = append(out.Items, SearchItem{Source: source, At: line.At, Level: line.Level, Text: text})
			} else {
				out.Truncated = true
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return scanned, readErr
		}
	}
	if scanned >= searchMaxPerSource {
		out.Truncated = true
	}
	return scanned, nil
}

func (l LogLine) LevelOr(fallback string) string {
	if l.Level == "" {
		return fallback
	}
	return l.Level
}
