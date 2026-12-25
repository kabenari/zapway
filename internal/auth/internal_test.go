package auth

import (
	"context"
	"errors"
	"testing"

	"github.com/zapway/zapway/internal/secrets"
)

// TestHasherBoundsConcurrency takes the only slot, then checks that a second
// Hash waits for it (a cancelled ctx is the only way out) and that it
// proceeds once the slot frees.
func TestHasherBoundsConcurrency(t *testing.T) {
	h := NewHasher(HasherOptions{Iterations: 1_000, MaxConcurrent: 1})
	h.sem <- struct{}{} // slot taken

	ctx, cancel := context.WithCancel(t.Context())
	errc := make(chan error, 1)
	go func() {
		_, err := h.Hash(ctx, secrets.NewSecret("correct horse battery"))
		errc <- err
	}()
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Errorf("waiting Hash = %v, want context.Canceled", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := h.Hash(t.Context(), secrets.NewSecret("correct horse battery"))
		done <- err
	}()
	<-h.sem // free the slot
	if err := <-done; err != nil {
		t.Errorf("Hash after release = %v", err)
	}
}
