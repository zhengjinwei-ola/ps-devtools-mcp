//go:build !linux

package monitor

import (
	"context"
	"testing"
)

func TestSystemNonLinuxUnsupported(t *testing.T) {
	p := NewSystemProvider()
	if got := p.Host(context.Background()); got.Quality != "unsupported" || len(got.Values) != 0 {
		t.Fatalf("host %+v", got)
	}
	if got := p.Process(context.Background(), 42); got.Quality != "unsupported" || got.Valid || len(got.Values) != 0 {
		t.Fatalf("process %+v", got)
	}
}
