// 对应 app/vertex/client_pool.py：按凭证隔离、流结束后才释放的有界客户端池。
//
// Python 版缓存的是 genai.Client / AsyncOpenAI 实例；Go 版直接缓存已经按凭证
// 与超时配置好的 *http.Client，语义保持一致：TTL 50 分钟、最多 128 个、
// 退役中的客户端在最后一个活跃流释放后才关闭。

package vertex

import (
	"net/http"
	"sync"
	"time"
)

const (
	// poolMaxClients 对应 _MAX_CLIENTS。
	poolMaxClients = 128
	// poolTTL 对应 _TTL_SECONDS。
	poolTTL = 50 * time.Minute
)

// poolKey 对应 Python 的客户端缓存键元组。
type poolKey struct {
	Kind     string
	Endpoint string
	Token    string
	Extra    string
}

// poolEntry 对应 _Entry dataclass。
type poolEntry struct {
	client  *http.Client
	created time.Time
	active  int
	retired bool
	closer  func(*http.Client)
}

// clientPool 对应 client_pool 的模块级状态。
type clientPool struct {
	mu       sync.Mutex
	order    []poolKey
	entries  map[poolKey]*poolEntry
	byClient map[*http.Client]*poolEntry
}

// newClientPool 构造空池。
func newClientPool() *clientPool {
	return &clientPool{
		entries:  map[poolKey]*poolEntry{},
		byClient: map[*http.Client]*poolEntry{},
	}
}

// closeEntry 对应 _close：先从索引移除，再关闭底层连接。
func (p *clientPool) closeEntry(entry *poolEntry) {
	delete(p.byClient, entry.client)
	if entry.closer != nil {
		entry.closer(entry.client)
		return
	}
	entry.client.CloseIdleConnections()
}

// retire 对应 _retire：标记退役，无活跃流时立即关闭。
func (p *clientPool) retire(entry *poolEntry) {
	entry.retired = true
	if entry.active > 0 {
		return
	}
	p.closeEntry(entry)
}

// get 对应 get_client：命中且未过期则复用，否则退役旧实例并新建。
func (p *clientPool) get(key poolKey, factory func() *http.Client, closer func(*http.Client)) *http.Client {
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if cached, ok := p.entries[key]; ok {
		delete(p.entries, key)
		p.removeOrder(key)
		if now.Sub(cached.created) < poolTTL {
			p.entries[key] = cached
			p.order = append(p.order, key)
			return cached.client
		}
		p.retire(cached)
	}
	client := factory()
	entry := &poolEntry{client: client, created: now, closer: closer}
	p.entries[key] = entry
	p.order = append(p.order, key)
	p.byClient[client] = entry
	for len(p.order) > poolMaxClients {
		oldest := p.order[0]
		p.order = p.order[1:]
		if old, ok := p.entries[oldest]; ok {
			delete(p.entries, oldest)
			p.retire(old)
		}
	}
	return client
}

// removeOrder 从 LRU 顺序中移除一个键。
func (p *clientPool) removeOrder(key poolKey) {
	for i, item := range p.order {
		if item == key {
			p.order = append(p.order[:i:i], p.order[i+1:]...)
			return
		}
	}
}

// retain 对应 retain：登记一个活跃流。未池化的客户端（含测试客户端）会在本次请求后关闭。
func (p *clientPool) retain(client *http.Client) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.byClient[client]
	if !ok {
		entry = &poolEntry{client: client, created: time.Now(), retired: true}
		p.byClient[client] = entry
	}
	entry.active++
}

// release 对应 release：最后一个活跃流结束时关闭退役客户端。
func (p *clientPool) release(client *http.Client) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.byClient[client]
	if !ok {
		return
	}
	entry.active--
	if entry.retired && entry.active == 0 {
		p.closeEntry(entry)
	}
}

// reset 对应 reset(namespace)：退役命名空间下的全部客户端。
func (p *clientPool) reset(namespace string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	retained := p.order[:0]
	for _, key := range p.order {
		if namespace != "" && key.Kind != namespace {
			retained = append(retained, key)
			continue
		}
		if entry, ok := p.entries[key]; ok {
			delete(p.entries, key)
			p.retire(entry)
		}
	}
	p.order = retained
}

// shutdown 对应 shutdown(namespace)：退役并等待（同步实现即立即关闭）。
func (p *clientPool) shutdown(namespace string) {
	p.reset(namespace)
}
