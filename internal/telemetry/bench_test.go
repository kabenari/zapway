package telemetry

import (
	"context"
	"testing"
	"time"
)

// BenchmarkPipelineEmit measures the queued path of Emit for an untagged event.
// It is not part of the gate.
func BenchmarkPipelineEmit(b *testing.B) {
	p := New(newFakeStore(), Options{QueueSize: 1 << 16})
	p.Start(context.Background())
	ev := testEvent("bench")
	b.ReportAllocs()
	for b.Loop() {
		p.Emit(ev)
	}
	b.StopTimer()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_ = p.Shutdown(ctx)
}

// BenchmarkPipelineEmitFull measures the overflow path: the queue is full
// because the writer is blocked in a store write.
func BenchmarkPipelineEmitFull(b *testing.B) {
	fs := newFakeStore()
	gate := make(chan struct{})
	fs.gate = gate
	p := New(fs, Options{QueueSize: 16, BatchSize: 1, FlushInterval: time.Hour})
	p.Start(context.Background())
	ev := testEvent("bench")
	p.Emit(ev) // BatchSize 1: the writer folds it and blocks in the store
	<-fs.entered
	for range 32 {
		p.Emit(ev)
	}
	b.ReportAllocs()
	for b.Loop() {
		p.Emit(ev)
	}
	b.StopTimer()
	close(gate)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_ = p.Shutdown(ctx)
}
