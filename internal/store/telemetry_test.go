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
	if id, k, err := s.TelemetryProject(ctx, tok); id != 1 || k != AllTelemetry || err != nil {
		t.Errorf("lookup: %d %+v %v", id, k, err)
	}
	// Choosing what to keep.
	if err := s.SetTelemetryKinds(ctx, 1, TelemetryKinds{HTTP: true}, 1); err != nil {
		t.Fatal(err)
	}
	if _, k, _ := s.TelemetryProject(ctx, tok); k != (TelemetryKinds{HTTP: true}) {
		t.Errorf("kinds after choosing: %+v", k)
	}
	if k, _ := s.TelemetryKinds(ctx, 2); k != AllTelemetry {
		t.Errorf("another project: %+v", k)
	}
	fresh, err := s.ReplaceTelemetryToken(ctx, 1, 1)
	if err != nil || fresh == tok {
		t.Fatalf("replace: %q %v", fresh, err)
	}
	if _, _, err := s.TelemetryProject(ctx, tok); !errors.Is(err, ErrNotFound) {
		t.Errorf("the old token still works: %v", err)
	}
	if got, _ := s.TelemetryToken(ctx, 1); got.Token != fresh || got.CreatedBy != "wigy" {
		t.Errorf("token = %+v", got)
	}
}
