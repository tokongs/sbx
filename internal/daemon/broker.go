package daemon

import (
	"sync"

	"github.com/tokongs/sbx/internal/api"
)

// Broker fans progress events out to every connected event stream.
type Broker struct {
	mu   sync.Mutex
	subs map[chan api.DownloadProgress]struct{}
}

// NewBroker returns an empty Broker.
func NewBroker() *Broker {
	return &Broker{subs: make(map[chan api.DownloadProgress]struct{})}
}

// Publish delivers p to all subscribers. Slow subscribers miss events instead of stalling the download.
func (b *Broker) Publish(p api.DownloadProgress) {
	b.mu.Lock()
	defer b.mu.Unlock()

	for ch := range b.subs {
		select {
		case ch <- p:
		default:
		}
	}
}

// Subscribe returns a channel of events and a function that ends the subscription.
func (b *Broker) Subscribe() (<-chan api.DownloadProgress, func()) {
	ch := make(chan api.DownloadProgress, 64)

	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()

	return ch, func() {
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
	}
}
