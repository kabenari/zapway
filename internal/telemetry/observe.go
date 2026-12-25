package telemetry

// Observer is a Sink that records metrics and a span for each event, then hands
// the event to Next. Any field may be nil. Like every Sink it never blocks:
// metrics are in memory and spans go to the SDK's bounded queue.
type Observer struct {
	Next    Sink
	Metrics *Metrics
	Tracing *Tracing
	// ProviderType reports the adapter type of a configured provider. It must
	// read only memory. With it set, a provider it does not know is not used as
	// a metric label, so label values stay bounded by the config.
	ProviderType func(orgID, slug string) (string, bool)
}

var _ Sink = Observer{}

// Emit implements Sink.
func (o Observer) Emit(ev Event) {
	var providerType string
	known := true
	if o.ProviderType != nil && ev.ProviderSlug != "" {
		providerType, known = o.ProviderType(ev.OrgID, ev.ProviderSlug)
	}
	if o.Metrics != nil {
		o.Metrics.observe(ev, known)
	}
	if o.Tracing != nil {
		o.Tracing.record(ev, providerType)
	}
	if o.Next != nil {
		o.Next.Emit(ev)
	}
}
