package testbot

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestPreflightRangesAuthorizeInclusiveBounds(t *testing.T) {
	ranges, err := ParsePreflightRanges(`[{"prefix":"55501000","from":2,"to":4},{"prefix":"55501000","from":6,"to":6},{"prefix":"5551","from":0,"to":0},{"prefix":"5550100000000","from":99,"to":99}]`)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	p, err := NewDevPreflight(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return jsonResponse(200, `{"success":true,"data":{"exist":false,"allow_sign_up":true}}`), nil
	})}, "99", ranges)
	if err != nil {
		t.Fatal(err)
	}
	ranges[0].From = 0 // The caller cannot change the validated scope.
	allowed := []string{"5550100002", "5550100003", "5550100004", "5550100006", "555100", "555010000000099"}
	for _, denied := range []string{"5550100000", "5550100001", "5550100005", "5550100007", "5550100102", "555010002"} {
		out, err := p.Check(context.Background(), CandidatePreflightInput{Area: "99", Numbers: []string{allowed[0], denied}})
		if err == nil || !strings.Contains(err.Error(), "not reserved") || strings.Contains(err.Error(), denied) || len(out.Candidates) != 0 || calls != 0 {
			t.Fatal("out-of-scope candidate must reject the whole batch before lookup without exposing the number")
		}
	}
	out, err := p.Check(context.Background(), CandidatePreflightInput{Area: "99", Numbers: allowed})
	if err != nil || calls != len(allowed) || len(out.Candidates) != len(allowed) {
		t.Fatalf("expected all authorized candidates to reach lookup: calls=%d err=%v", calls, err)
	}
}

func TestParsePreflightRangesRejectsInvalidScope(t *testing.T) {
	for name, raw := range map[string]string{
		"empty":          ``,
		"null":           `null`,
		"empty list":     `[]`,
		"null entry":     `[null]`,
		"legacy list":    `["5550100002"]`,
		"trailing":       `[{"prefix":"55501000","from":2,"to":4}] []`,
		"unknown field":  `[{"prefix":"55501000","from":2,"to":4,"width":3}]`,
		"duplicate key":  `[{"prefix":"55501000","from":4,"from":2,"to":4}]`,
		"missing bound":  `[{"prefix":"55501000","to":4}]`,
		"null bound":     `[{"prefix":"55501000","from":0,"to":null}]`,
		"string bound":   `[{"prefix":"55501000","from":"2","to":4}]`,
		"fraction":       `[{"prefix":"55501000","from":2.1,"to":4}]`,
		"negative":       `[{"prefix":"55501000","from":-1,"to":4}]`,
		"reversed":       `[{"prefix":"55501000","from":4,"to":2}]`,
		"wide suffix":    `[{"prefix":"55501000","from":2,"to":100}]`,
		"short prefix":   `[{"prefix":"555","from":2,"to":4}]`,
		"long prefix":    `[{"prefix":"55501000000000","from":2,"to":4}]`,
		"leading zero":   `[{"prefix":"05501000","from":2,"to":4}]`,
		"unicode prefix": `[{"prefix":"５5501000","from":2,"to":4}]`,
		"overlap":        `[{"prefix":"55501000","from":3,"to":4},{"prefix":"55501000","from":2,"to":3}]`,
		"over total cap": `[{"prefix":"55501000","from":0,"to":99},{"prefix":"55501001","from":0,"to":0}]`,
	} {
		t.Run(name, func(t *testing.T) {
			ranges, err := ParsePreflightRanges(raw)
			if err == nil || len(ranges) != 0 || strings.Contains(err.Error(), "55501000") {
				t.Fatal("invalid configuration must yield no scope and no raw configuration in the error")
			}
		})
	}
}

func TestNewDevPreflightValidatesProgrammaticRanges(t *testing.T) {
	invalid := []PreflightRange{{Prefix: "55501000", From: 0, To: 100}}
	if p, err := NewDevPreflight(&http.Client{}, "99", invalid); err == nil || p != nil {
		t.Fatal("constructor accepted an invalid scope")
	}
}
