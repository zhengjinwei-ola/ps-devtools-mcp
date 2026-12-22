package processlogs

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/olaola-chat/ps-devtools-mcp/internal/redact"
)

const (
	followMaxLines      = 200
	followDefaultLines  = 100
	searchMaxSources    = 3
	searchMaxWindow     = time.Hour
	searchMaxPerSource  = 2 << 20
	searchMaxItems      = 200
	searchDefaultLimit  = 100
	searchBudget        = 3 * time.Second
	searchMaxValueRunes = 128
	// readChunkCap bounds a single logical line: bufio.ReadBytes would
	// otherwise allocate without limit on newline-free spans (giant lines or
	// binary data matched by an allowlisted glob).
	readChunkCap = 1 << 20
)

// errCursorKeyUnavailable fails closed when the process cannot source a
// random cursor key: cursors must never fall back to a forgeable constant.
var errCursorKeyUnavailable = errors.New("cursor key unavailable")

// mustNewCursorKey fails closed when crypto/rand is unavailable: serving
// cursors under a forgeable constant key would let clients rewind or skip
// arbitrary offsets.
func mustNewCursorKey() []byte {
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		panic(errCursorKeyUnavailable)
	}
	return key[:]
}

var cursorKey = mustNewCursorKey()

// FollowInput addresses a whitelisted source; the cursor is an opaque HMAC
// over (source, offset, content anchor) so clients cannot forge offsets.
type FollowInput struct {
	Source string `json:"source" jsonschema:"Process log source name from the server-side allowlist."`
	Cursor string `json:"cursor,omitempty" jsonschema:"Opaque next cursor from the previous follow response. Omit to read from the start."`
	Lines  int    `json:"lines,omitempty" jsonschema:"Maximum lines to return; zero uses 100, capped at 200."`
}

type LogLine struct {
	At    *time.Time `json:"at,omitempty"`
	Level string     `json:"level,omitempty"`
	Text  string     `json:"text"`
}

type FollowOutput struct {
	Lines            []LogLine `json:"lines"`
	Next             string    `json:"next"`
	Rotated          bool      `json:"rotated"`
	Truncated        bool      `json:"truncated"`
	Gap              bool      `json:"gap"`
	DroppedLongLines int       `json:"dropped_long_lines"`
}

var logLinePattern = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(?:[.,]\d{1,3})?)\s+(TRACE|DEBUG|INFO|NOTICE|WARN|WARNING|ERROR|FATAL|CRITICAL|PANIC)\b\s?(.*)$`)

func parseLogLine(raw string) LogLine {
	line := LogLine{Text: raw}
	if m := logLinePattern.FindStringSubmatch(raw); m != nil {
		stamp := strings.ReplaceAll(strings.ReplaceAll(m[1], " ", "T"), ",", ".")
		if at, err := time.Parse("2006-01-02T15:04:05.000", stamp); err == nil {
			line.At = &at
		} else if at, err := time.Parse("2006-01-02T15:04:05", stamp); err == nil {
			line.At = &at
		}
		line.Level = m[2]
		if line.Level == "WARNING" {
			line.Level = "WARN"
		}
	}
	return line
}

// normalizeLevel maps common raw log level aliases onto the canonical set so
// users can filter on the level exactly as it appears in their logs.
func normalizeLevel(level string) string {
	switch strings.ToUpper(level) {
	case "WARNING":
		return "WARN"
	case "NOTICE":
		return "INFO"
	case "CRITICAL", "PANIC":
		return "FATAL"
	default:
		return strings.ToUpper(level)
	}
}

func cursorMAC(source string, offset int64, anchor [16]byte) []byte {
	mac := hmac.New(sha256.New, cursorKey)
	_, _ = mac.Write([]byte(source))
	var off [8]byte
	binary.BigEndian.PutUint64(off[:], uint64(offset))
	_, _ = mac.Write(off[:])
	_, _ = mac.Write(anchor[:])
	return mac.Sum(nil)
}

func encodeCursor(source string, offset int64, anchor [16]byte) string {
	var off [8]byte
	binary.BigEndian.PutUint64(off[:], uint64(offset))
	payload := append(off[:], anchor[:]...)
	mac := hmac.New(sha256.New, cursorKey)
	_, _ = mac.Write([]byte(source))
	_, _ = mac.Write(payload)
	return hex.EncodeToString(payload) + hex.EncodeToString(mac.Sum(nil))
}

func decodeCursor(source, cursor string) (offset int64, anchor [16]byte, ok bool) {
	if len(cursor) != 2*(24+32) {
		return 0, [16]byte{}, false
	}
	payload, err := hex.DecodeString(cursor[:2*24])
	if err != nil || len(payload) != 24 {
		return 0, [16]byte{}, false
	}
	sig, err := hex.DecodeString(cursor[2*24:])
	if err != nil {
		return 0, [16]byte{}, false
	}
	mac := hmac.New(sha256.New, cursorKey)
	_, _ = mac.Write([]byte(source))
	_, _ = mac.Write(payload)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return 0, [16]byte{}, false
	}
	offset = int64(binary.BigEndian.Uint64(payload[:8]))
	if offset < 0 {
		return 0, [16]byte{}, false
	}
	copy(anchor[:], payload[8:24])
	return offset, anchor, true
}

func (s *Service) Follow(ctx context.Context, input FollowInput) (FollowOutput, error) {
	if err := ctx.Err(); err != nil {
		return FollowOutput{}, err
	}
	sourceName := strings.TrimSpace(input.Source)
	source, ok := s.sources[sourceName]
	if !ok {
		return FollowOutput{}, fmt.Errorf("unknown process log source %q", input.Source)
	}
	lines := input.Lines
	if lines == 0 {
		lines = followDefaultLines
	}
	if lines < 1 || lines > followMaxLines {
		return FollowOutput{}, fmt.Errorf("lines must be between 1 and %d", followMaxLines)
	}
	path := newestSourceFile(source.Patterns)
	if path == "" {
		return FollowOutput{}, fmt.Errorf("no active log file for source %q", input.Source)
	}
	info, err := os.Stat(path)
	if err != nil {
		return FollowOutput{}, fmt.Errorf("stat log file: %w", err)
	}
	out := FollowOutput{Lines: []LogLine{}}
	// Forward cursor semantics: no cursor reads from the file start (bounded
	// per poll), the returned next cursor advances after the last complete
	// line, so polling drains the backlog and then tails the live file.
	// Each cursor carries a 16-byte anchor = SHA-256 over the last 64 bytes
	// before the offset; a mismatch on the next poll means the file was
	// rotated away or truncated in place, because appends never alter
	// existing bytes.
	offset := int64(0)
	var anchor [16]byte
	if input.Cursor != "" {
		off, curAnchor, valid := decodeCursor(sourceName, input.Cursor)
		if !valid {
			return FollowOutput{}, fmt.Errorf("invalid follow cursor")
		}
		if off <= info.Size() && fileAnchor(path, off) == curAnchor {
			offset = off
			anchor = curAnchor
		} else {
			out.Rotated = true
			out.Gap = true
		}
	}

	file, err := os.Open(path)
	if err != nil {
		return FollowOutput{}, fmt.Errorf("open log file: %w", err)
	}
	defer file.Close()
	if _, err := file.Seek(offset, 0); err != nil {
		return FollowOutput{}, fmt.Errorf("seek log file: %w", err)
	}
	reader := bufio.NewReaderSize(file, 64<<10)
	for len(out.Lines) < lines {
		chunk, readErr := reader.ReadSlice('\n')
		if errors.Is(readErr, bufio.ErrBufferFull) {
			// Oversized span: drop it bounded-chunk by bounded-chunk instead
			// of letting ReadBytes allocate without limit.
			out.DroppedLongLines++
			out.Truncated = true
			skip := chunk
			for errors.Is(readErr, bufio.ErrBufferFull) {
				offset += int64(len(skip))
				skip, readErr = reader.ReadSlice('\n')
			}
			if len(skip) == 0 && readErr != nil && !errors.Is(readErr, io.EOF) {
				return FollowOutput{}, fmt.Errorf("read log file: %w", readErr)
			}
			if len(skip) > 0 {
				offset += int64(len(skip)) // consumes the newline if any
			}
			if ctx.Err() != nil {
				return FollowOutput{}, ctx.Err()
			}
			continue
		}
		if len(chunk) == 0 {
			break
		}
		complete := bytes.HasSuffix(chunk, []byte{'\n'})
		if readErr != nil && !complete {
			break // half line: leave for the next poll
		}
		offset += int64(len(chunk))
		trimmed := strings.TrimRight(string(chunk), "\r\n")
		if utf8.RuneCountInString(trimmed) > s.maxLineBytes {
			out.DroppedLongLines++
			out.Truncated = true
		} else {
			// Same redaction contract as the Tail path: secrets are masked
			// before the line ever leaves the process.
			out.Lines = append(out.Lines, parseLogLine(redact.Text(trimmed)))
		}
		if ctx.Err() != nil {
			return FollowOutput{}, ctx.Err()
		}
	}
	// The anchor must reflect the bytes actually consumed this round so a
	// truncation between polls is detected even when no lines were returned.
	anchor = fileAnchor(path, offset)
	out.Next = encodeCursor(sourceName, offset, anchor)
	return out, nil
}

// fileAnchor hashes up to the 64 bytes immediately before offset; offset 0
// yields the zero anchor (start of file needs no validation).
func fileAnchor(path string, offset int64) [16]byte {
	var anchor [16]byte
	if offset <= 0 {
		return anchor
	}
	file, err := os.Open(path)
	if err != nil {
		return anchor
	}
	defer file.Close()
	start := offset - 64
	if start < 0 {
		start = 0
	}
	window := make([]byte, offset-start)
	if _, err := file.ReadAt(window, start); err != nil {
		return anchor
	}
	sum := sha256.Sum256(window)
	copy(anchor[:], sum[:16])
	return anchor
}

// newestSourceFile picks the lexicographically newest match, matching the
// time-ordered rotation naming Supervisor uses (app.log, app.log.1, ...).
func newestSourceFile(patterns []string) string {
	var newest string
	for _, pattern := range patterns {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			continue
		}
		for _, match := range matches {
			if newest == "" || match > newest {
				newest = match
			}
		}
	}
	return newest
}
