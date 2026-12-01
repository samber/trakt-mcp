package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ory/fosite"
)

const testJTI = "jti-1"

func TestClientAssertionJWT_ReplayRefused(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	s.now = func() time.Time { return testNow }

	if err := s.ClientAssertionJWTValid(ctx, testJTI); err != nil {
		t.Fatalf("fresh jti: %v", err)
	}

	if err := s.SetClientAssertionJWT(ctx, testJTI, testNow.Add(time.Minute)); err != nil {
		t.Fatalf("SetClientAssertionJWT: %v", err)
	}

	if err := s.ClientAssertionJWTValid(ctx, testJTI); !errors.Is(err, fosite.ErrJTIKnown) {
		t.Errorf("replayed jti: err = %v, want ErrJTIKnown", err)
	}

	if err := s.SetClientAssertionJWT(ctx, testJTI, testNow.Add(time.Minute)); !errors.Is(err, fosite.ErrJTIKnown) {
		t.Errorf("second Set: err = %v, want ErrJTIKnown", err)
	}

	if err := s.ClientAssertionJWTValid(ctx, "jti-other"); err != nil {
		t.Errorf("unrelated jti refused: %v", err)
	}
}

func TestClientAssertionJWT_ExpiredJTIIsReusable(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	now := testNow
	s.now = func() time.Time { return now }

	if err := s.SetClientAssertionJWT(ctx, testJTI, testNow.Add(time.Minute)); err != nil {
		t.Fatalf("SetClientAssertionJWT: %v", err)
	}

	// Pivot: the row still counts at its exact expiry second.
	now = testNow.Add(time.Minute)

	if err := s.ClientAssertionJWTValid(ctx, testJTI); !errors.Is(err, fosite.ErrJTIKnown) {
		t.Errorf("jti at its expiry second: err = %v, want ErrJTIKnown", err)
	}

	now = testNow.Add(time.Minute + time.Second)

	if err := s.ClientAssertionJWTValid(ctx, testJTI); err != nil {
		t.Errorf("expired jti still refused: %v", err)
	}

	if err := s.SetClientAssertionJWT(ctx, testJTI, now.Add(time.Minute)); err != nil {
		t.Errorf("Set over an expired row: %v", err)
	}

	if err := s.ClientAssertionJWTValid(ctx, testJTI); !errors.Is(err, fosite.ErrJTIKnown) {
		t.Errorf("renewed jti: err = %v, want ErrJTIKnown", err)
	}
}

// TestClientAssertionJWT_ConcurrentReplay races the same jti: fosite checks
// then sets, so Set itself must pick exactly one winner.
func TestClientAssertionJWT_ConcurrentReplay(t *testing.T) {
	t.Parallel()

	const racers = 16

	ctx := context.Background()
	s := openTemp(t)
	s.now = func() time.Time { return testNow }

	var (
		wg   sync.WaitGroup
		wins atomic.Int32
	)

	start := make(chan struct{})

	for range racers {
		wg.Go(func() {
			<-start

			if err := s.SetClientAssertionJWT(ctx, testJTI, testNow.Add(time.Minute)); err == nil {
				wins.Add(1)
			}
		})
	}

	close(start)
	wg.Wait()

	if got := wins.Load(); got != 1 {
		t.Errorf("%d racers accepted the same jti, want exactly 1", got)
	}
}

func TestSetClientAssertionJWT_RefusesUnboundedOrBadInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		jti  string
		exp  time.Time
		ok   bool
	}{
		{"at the lifetime cap", testJTI, testNow.Add(maxAssertionLifetime), true},
		{"one second over the cap", testJTI, testNow.Add(maxAssertionLifetime + time.Second), false},
		{"expires now", testJTI, testNow, false},
		{"already expired", testJTI, testNow.Add(-time.Second), false},
		{"empty jti", "", testNow.Add(time.Minute), false},
		{"jti at the length cap", strings.Repeat("a", maxAssertionIDBytes), testNow.Add(time.Minute), true},
		{"jti over the length cap", strings.Repeat("a", maxAssertionIDBytes+1), testNow.Add(time.Minute), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := openTemp(t)
			s.now = func() time.Time { return testNow }

			err := s.SetClientAssertionJWT(context.Background(), tt.jti, tt.exp)
			if (err == nil) != tt.ok {
				t.Fatalf("err = %v, want ok=%v", err, tt.ok)
			}

			if !tt.ok && tt.jti != "" {
				// A refused assertion must leave no row behind.
				if n := countRows(t, s, `SELECT count(*) FROM oauth_client_assertions`); n != 0 {
					t.Errorf("%d rows after a refused Set", n)
				}
			}
		})
	}
}

func TestDeleteExpired_DropsExpiredAssertions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	now := testNow
	s.now = func() time.Time { return now }

	if err := s.SetClientAssertionJWT(ctx, "short", testNow.Add(time.Minute)); err != nil {
		t.Fatalf("Set short: %v", err)
	}

	if err := s.SetClientAssertionJWT(ctx, "long", testNow.Add(10*time.Minute)); err != nil {
		t.Fatalf("Set long: %v", err)
	}

	n, err := s.DeleteExpired(ctx, testNow.Add(time.Minute+time.Second))
	if err != nil {
		t.Fatalf("DeleteExpired: %v", err)
	}

	if n != 1 {
		t.Errorf("deleted %d rows, want 1", n)
	}

	now = testNow.Add(time.Minute + time.Second)

	if err := s.ClientAssertionJWTValid(ctx, "long"); !errors.Is(err, fosite.ErrJTIKnown) {
		t.Errorf("live jti dropped: err = %v", err)
	}
}
