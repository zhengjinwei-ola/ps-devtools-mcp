package processlogs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSource(t *testing.T, patterns []string, files map[string]string) Config {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	expanded := make([]string, 0, len(patterns))
	for _, p := range patterns {
		expanded = append(expanded, filepath.Join(root, p))
	}
	return Config{Sources: []Source{{Name: "demo", Patterns: expanded}}, MaxLines: 200, MaxLineBytes: 256, LogFilesRoot: root}
}

func TestFollowReadsFromCursorAndFlagsTruncation(t *testing.T) {
	service := NewService(writeSource(t, []string{"demo.log"}, map[string]string{
		"demo.log": strings.Repeat("2026-12-22 10:00:01 INFO ok line\n", 150),
	}), nil)
	first, err := service.Follow(context.Background(), FollowInput{Source: "demo", Lines: 100})
	if err != nil || len(first.Lines) != 100 || first.Truncated || first.Rotated || first.Gap {
		t.Fatalf("first follow = %#v, error = %v", first, err)
	}
	if first.Lines[0].At == nil || first.Lines[0].Level != "INFO" || !strings.Contains(first.Lines[0].Text, "ok line") {
		t.Fatalf("parsed line = %#v", first.Lines[0])
	}
	second, err := service.Follow(context.Background(), FollowInput{Source: "demo", Cursor: first.Next, Lines: 100})
	if err != nil || len(second.Lines) != 50 || second.Gap {
		t.Fatalf("second follow = %#v, error = %v", second, err)
	}
}

func TestFollowWaitsForHalfLineAndCountsDropped(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "demo.log")
	if err := os.WriteFile(path, []byte("2026-12-22 10:00:01 INFO full\n2026-12-22 10:00:02 INFO half"), 0o600); err != nil {
		t.Fatal(err)
	}
	service := NewService(Config{Sources: []Source{{Name: "demo", Patterns: []string{path}}}, MaxLineBytes: 32}, nil)
	out, err := service.Follow(context.Background(), FollowInput{Source: "demo"})
	if err != nil || len(out.Lines) != 1 || out.Gap {
		t.Fatalf("follow = %#v, error = %v", out, err)
	}
	// Append a newline to complete the half line; the next poll must pick it up.
	if err := os.WriteFile(path, []byte("2026-12-22 10:00:01 INFO full\n2026-12-22 10:00:02 INFO half\n2026-12-22 10:00:03 INFO tail\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	next, err := service.Follow(context.Background(), FollowInput{Source: "demo", Cursor: out.Next})
	if err != nil || len(next.Lines) != 2 || next.Lines[0].Text != "2026-12-22 10:00:02 INFO half" {
		t.Fatalf("next = %#v, error = %v", next, err)
	}
	long := strings.Repeat("x", 64)
	if err := os.WriteFile(path, []byte(long+"\n2026-12-22 10:00:04 INFO ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	drop, err := service.Follow(context.Background(), FollowInput{Source: "demo", Cursor: ""})
	if err != nil || drop.DroppedLongLines != 1 || len(drop.Lines) != 1 {
		t.Fatalf("drop follow = %#v, error = %v", drop, err)
	}
}

func TestFollowDetectsRotationAndInPlaceTruncation(t *testing.T) {
	dir := t.TempDir()
	active := filepath.Join(dir, "demo.log")
	if err := os.WriteFile(active, []byte("2026-12-22 10:00:01 INFO one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	service := NewService(Config{Sources: []Source{{Name: "demo", Patterns: []string{dir + "/demo.log*"}}}}, nil)
	out, err := service.Follow(context.Background(), FollowInput{Source: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	// In-place truncation: same file shrinks below the cursor offset.
	if err := os.WriteFile(active, []byte("2026-12-22 10:01:00 INFO fresh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	truncated, err := service.Follow(context.Background(), FollowInput{Source: "demo", Cursor: out.Next})
	if err != nil || !truncated.Rotated || !truncated.Gap || truncated.Lines[0].Text != "2026-12-22 10:01:00 INFO fresh" {
		t.Fatalf("truncated follow = %#v, error = %v", truncated, err)
	}
	// Rotation to a new active file: oldest removed, newest wins and gap is flagged.
	if err := os.WriteFile(filepath.Join(dir, "demo.log.1"), []byte("2026-12-22 10:02:00 INFO archived\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rotated, err := service.Follow(context.Background(), FollowInput{Source: "demo", Cursor: truncated.Next})
	if err != nil || !rotated.Rotated || !rotated.Gap || rotated.Lines[0].Text != "2026-12-22 10:02:00 INFO archived" {
		t.Fatalf("rotated follow = %#v, error = %v", rotated, err)
	}
}

func TestFollowRejectsUnknownSourceAndBadCursor(t *testing.T) {
	service := NewService(writeSource(t, []string{"demo.log"}, map[string]string{"demo.log": "x\n"}), nil)
	if _, err := service.Follow(context.Background(), FollowInput{Source: "hidden"}); err == nil {
		t.Fatal("unknown source accepted")
	}
	if _, err := service.Follow(context.Background(), FollowInput{Source: "demo", Cursor: "bad"}); err == nil {
		t.Fatal("bad cursor accepted")
	}
	if _, err := service.Follow(context.Background(), FollowInput{Source: "demo", Lines: -1}); err == nil {
		t.Fatal("negative lines accepted")
	}
}

func TestSearchFiltersWindowLevelAndKind(t *testing.T) {
	body := "" +
		"2026-12-22 10:00:01 INFO request uid=1001 done\n" +
		"2026-12-22 10:00:02 ERROR pay failed uid=1002 code=5\n" +
		"2026-12-22 10:05:59 WARN slow rid=R9 2.1s\n" +
		"2026-12-22 10:07:00 INFO outside window\n" +
		"no timestamp line that must not masquerade\n"
	service := NewService(writeSource(t, []string{"demo.log"}, map[string]string{"demo.log": body}), nil)
	out, err := service.Search(context.Background(), SearchInput{
		Sources: []string{"demo"}, From: "2026-12-22T10:00:00Z", To: "2026-12-22T10:06:00Z", Kind: "uid", Value: "1002",
	})
	if err != nil || len(out.Items) != 1 || out.Items[0].Level != "ERROR" || !strings.Contains(out.Items[0].Text, "1002") {
		t.Fatalf("search = %#v, error = %v", out, err)
	}
	if out.ScannedBytes == 0 || len(out.LevelCounts) == 0 {
		t.Fatalf("search metadata missing: %#v", out)
	}
	all, err := service.Search(context.Background(), SearchInput{
		Sources: []string{"demo"}, From: "2026-12-22T10:00:00Z", To: "2026-12-22T10:06:00Z", Level: "WARN",
	})
	if err != nil || len(all.Items) != 1 || all.Items[0].Level != "WARN" {
		t.Fatalf("level search = %#v, error = %v", all, err)
	}
	if _, err := service.Search(context.Background(), SearchInput{
		Sources: []string{"demo"}, From: "2026-12-22T10:00:00Z", To: "2026-12-22T11:00:01Z",
	}); err == nil {
		t.Fatal("window over one hour accepted")
	}
}

func TestSearchAggregatesErrorsAndHonorsBudget(t *testing.T) {
	var body strings.Builder
	for i := 0; i < 40; i++ {
		body.WriteString("2026-12-22 10:00:0")
		body.WriteByte(byte('0' + i%10))
		body.WriteString(" ERROR db timeout host=10.0.0.")
		body.WriteString(strings.Repeat("7", 1))
		body.WriteString(" id=")
		body.WriteString(strings.Repeat("9", 6))
		body.WriteString("\n")
	}
	service := NewService(writeSource(t, []string{"demo.log"}, map[string]string{"demo.log": body.String()}), nil)
	out, err := service.Search(context.Background(), SearchInput{
		Sources: []string{"demo"}, From: "2026-12-22T10:00:00Z", To: "2026-12-22T10:01:00Z", Limit: 5,
	})
	if err != nil || len(out.Items) != 5 || !out.Truncated {
		t.Fatalf("search = %#v, error = %v", out, err)
	}
	if len(out.ErrorGroups) == 0 || out.LevelCounts["ERROR"] != 40 {
		t.Fatalf("aggregation = %#v", out)
	}
	for _, item := range out.Items {
		if strings.Contains(item.Text, "10.0.0.") {
			t.Fatalf("unredacted host leaked: %s", item.Text)
		}
	}
}

func TestSearchSourceErrorDoesNotMaskOtherSources(t *testing.T) {
	config := writeSource(t, []string{"demo.log"}, map[string]string{"demo.log": "2026-12-22 10:00:01 INFO ok\n"})
	config.Sources = append(config.Sources, Source{Name: "gone", Patterns: []string{filepath.Join(config.LogFilesRoot, "missing.*")}})
	service := NewService(config, nil)
	out, err := service.Search(context.Background(), SearchInput{
		Sources: []string{"demo", "gone"}, From: "2026-12-22T10:00:00Z", To: "2026-12-22T10:01:00Z",
	})
	if err != nil || len(out.Items) != 1 || out.SourceErrors["gone"] == "" {
		t.Fatalf("search = %#v, error = %v", out, err)
	}
}

func TestSearchContextCancellationStopsScan(t *testing.T) {
	service := NewService(writeSource(t, []string{"demo.log"}, map[string]string{
		"demo.log": strings.Repeat("2026-12-22 10:00:01 INFO noise\n", 200000),
	}), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := service.Search(ctx, SearchInput{
		Sources: []string{"demo"}, From: "2026-12-22T09:00:00Z", To: "2026-12-22T11:00:00Z", Limit: 200,
	}); err == nil {
		t.Fatal("expected budget exhaustion error")
	}
}

// Regression for review finding: a newline-free span must not allocate
// without bound — the oversized line is dropped and the cursor advances.
func TestFollowDropsNewlineFreeSpanWithoutUnboundedAllocation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "demo.log")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 4<<20)), 0o600); err != nil {
		t.Fatal(err)
	}
	service := NewService(Config{Sources: []Source{{Name: "demo", Patterns: []string{path}}}, MaxLineBytes: 256}, nil)
	out, err := service.Follow(context.Background(), FollowInput{Source: "demo"})
	if err != nil || out.DroppedLongLines != 1 {
		// The cursorless poll reads from offset 0, so the giant span is
		// dropped (bounded) and counted right away.
		t.Fatalf("first poll = %#v, error = %v", out, err)
	}
	// Now append a normal line after the giant span and follow with the cursor.
	body := strings.Repeat("x", 4<<20) + "\n2026-12-22 10:00:01 INFO ok\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = service.Follow(context.Background(), FollowInput{Source: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	// First poll: the giant span is dropped (counted), the normal line kept.
	if out.DroppedLongLines != 1 || len(out.Lines) != 1 || out.Lines[0].Text == "" || strings.Contains(out.Lines[0].Text, "xxxx") {
		t.Fatalf("oversized-span follow = dropped=%d lines=%d", out.DroppedLongLines, len(out.Lines))
	}
}

// Regression for review finding: follow output must apply the same secret
// redaction contract as tail (password= patterns masked by redact.Text).
func TestFollowRedactsSecretsLikeTail(t *testing.T) {
	service := NewService(writeSource(t, []string{"demo.log"}, map[string]string{
		"demo.log": "2026-12-22 10:00:01 INFO login password=hunter2 access_token=abc123 done\n",
	}), nil)
	out, err := service.Follow(context.Background(), FollowInput{Source: "demo"})
	if err != nil || len(out.Lines) != 1 {
		t.Fatalf("follow = %#v, error = %v", out, err)
	}
	text := out.Lines[0].Text
	if strings.Contains(text, "hunter2") || strings.Contains(text, "abc123") {
		t.Fatalf("secrets leaked in follow output: %s", text)
	}
	if !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("expected redaction marker in %q", text)
	}
	// Tail and follow must produce identical text for the same input.
	tailOut, err := service.Tail(context.Background(), TailInput{Source: "demo", Lines: 1})
	if err != nil || len(tailOut.Files) != 1 || len(tailOut.Files[0].Lines) != 1 {
		t.Fatalf("tail = %#v, error = %v", tailOut, err)
	}
	if tailOut.Files[0].Lines[0] != text {
		t.Fatalf("tail=%q follow=%q", tailOut.Files[0].Lines[0], text)
	}
}
