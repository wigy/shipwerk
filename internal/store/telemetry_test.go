package store

import (
	"context"
	"errors"
	"testing"
)

func TestTelemetryToken(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if _, err := s.TelemetryToken(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("before: %v", err)
	}
	tok, err := s.EnsureTelemetryToken(ctx, 1, 1)
	if err != nil || len(tok) < 30 {
		t.Fatalf("%q %v", tok, err)
	}
	if again, _ := s.EnsureTelemetryToken(ctx, 1, 1); again != tok {
		t.Errorf("ensure made a new token")
	}
	if id, err := s.TelemetryProject(ctx, tok); id != 1 || err != nil {
		t.Errorf("lookup: %d %v", id, err)
	}
	fresh, err := s.ReplaceTelemetryToken(ctx, 1, 1)
	if err != nil || fresh == tok {
		t.Fatalf("replace: %q %v", fresh, err)
	}
	if _, err := s.TelemetryProject(ctx, tok); !errors.Is(err, ErrNotFound) {
		t.Errorf("the old token still works: %v", err)
	}
	if got, _ := s.TelemetryToken(ctx, 1); got.Token != fresh || got.CreatedBy != "wigy" {
		t.Errorf("token = %+v", got)
	}
}
