package snapshot

import "testing"

func TestKeyByIDEmpty(t *testing.T) {
	if k, ok := NewHolder().Current().KeyByID("key_x"); ok || k != nil {
		t.Errorf("KeyByID on the empty snapshot = %v, %v", k, ok)
	}
}
