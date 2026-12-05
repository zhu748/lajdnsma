package vertex

import (
	"container/list"
	"net/http"
	"sync"
	"time"
)

const (
	poolMaxClients = 128
	poolTTL        = 50 * time.Minute
)

type poolKey struct {
	Kind     string
	Endpoint string
	Token    string
	Extra    string
	Identity credentialIdentity
}

type poolEntry struct {
	key     poolKey
	client  *http.Client
	created time.Time
	active  int
	retired bool
}

type clientPool struct {
	mu      sync.Mutex
	order   list.List
	entries map[poolKey]*list.Element
}

func newClientPool() *clientPool {
	return &clientPool{entries: make(map[poolKey]*list.Element)}
}

// acquire registers use before making the client available to the caller.
func (p *clientPool) acquire(key poolKey, factory func() *http.Client) (*http.Client, func()) {
	var retired *http.Client
	p.mu.Lock()
	defer func() {
		p.mu.Unlock()
		if retired != nil {
			retired.CloseIdleConnections()
		}
	}()
	now := time.Now()
	var entry *poolEntry
	if element := p.entries[key]; element != nil {
		cached := element.Value.(*poolEntry)
		if now.Sub(cached.created) < poolTTL {
			p.order.MoveToBack(element)
			entry = cached
		} else {
			retired = p.retireLocked(element)
		}
	}
	if entry == nil {
		entry = &poolEntry{key: key, client: factory(), created: now}
		p.entries[key] = p.order.PushBack(entry)
		if p.order.Len() > poolMaxClients {
			retired = p.retireLocked(p.order.Front())
		}
	}
	entry.active++
	var releaseOnce sync.Once
	return entry.client, func() {
		releaseOnce.Do(func() { p.release(entry) })
	}
}

// retireLocked removes the entry from lookup. The last user closes its transport.
func (p *clientPool) retireLocked(element *list.Element) *http.Client {
	entry := element.Value.(*poolEntry)
	delete(p.entries, entry.key)
	p.order.Remove(element)
	entry.retired = true
	if entry.active == 0 {
		return entry.client
	}
	return nil
}

func (p *clientPool) release(entry *poolEntry) {
	p.mu.Lock()
	entry.active--
	closeClient := entry.retired && entry.active == 0
	p.mu.Unlock()
	if closeClient {
		entry.client.CloseIdleConnections()
	}
}

func (p *clientPool) reset(namespace string) {
	var retired []*http.Client
	p.mu.Lock()
	for element := p.order.Front(); element != nil; {
		next := element.Next()
		entry := element.Value.(*poolEntry)
		if namespace == "" || entry.key.Kind == namespace {
			if client := p.retireLocked(element); client != nil {
				retired = append(retired, client)
			}
		}
		element = next
	}
	p.mu.Unlock()
	for _, client := range retired {
		client.CloseIdleConnections()
	}
}
