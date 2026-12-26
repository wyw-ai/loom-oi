package oic

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Every replica is a whole runtime group. Publication, access checks and call ID
// deduplication live on the single parent loadedApp. Host.mu guards membership
// and admission. Host.lifecycle serializes the controller and operator changes.
type replicaKey struct{}
type replicaMember struct {
	group               *loadedApp
	id, tree, restartID string
	draining            bool
	httpPort            int
	unhealthy           bool
	requests            atomic.Int64
	events              atomic.Int64
	streamCtx           context.Context
	stopStreams         context.CancelFunc
}
type workerPool struct {
	members []*replicaMember
	cursor  uint64
	server  *http.Server
	stop    context.CancelFunc
	watch   context.Context
}

func newPool(parent context.Context) *workerPool {
	p := new(workerPool)
	p.watch, p.stop = context.WithCancel(parent)
	return p
}
func (p *workerPool) close() {
	p.stop()
	if p.server != nil {
		_ = p.server.Close()
	}
	for _, m := range p.members {
		m.stopStreams()
	}
}
func (m *replicaMember) alive() bool {
	for _, w := range m.group.workers {
		if !w.alive.Load() {
			return false
		}
	}
	return len(m.group.workers) > 0
}
func (m *replicaMember) ready() bool { return !m.draining && !m.unhealthy && m.alive() }
func (m *replicaMember) action(name string) *worker {
	if !m.ready() {
		return nil
	}
	return m.group.workers[m.group.spec.actionRuntime[name]]
}
func (p *workerPool) ready() int {
	count := 0
	for _, m := range p.members {
		if m.ready() {
			count++
		}
	}
	return count
}
func (p *workerPool) pick(name string, pin *worker, advance bool) *worker {
	n := len(p.members)
	for i := 0; i < n; i++ {
		idx := (int(p.cursor%uint64(n)) + i) % n
		w := p.members[idx].action(name)
		if w != nil && (pin == nil || w == pin) {
			if advance {
				p.cursor = uint64(idx + 1)
			}
			return w
		}
	}
	return nil
}
func (p *workerPool) memberOf(w *worker) *replicaMember {
	for _, m := range p.members {
		for _, x := range m.group.workers {
			if x == w {
				return m
			}
		}
	}
	return nil
}

func (a *loadedApp) indexMembers() {
	a.workers = make(map[string]*worker)
	for _, member := range a.pool.members {
		for _, w := range member.group.workers {
			a.workers[w.identity] = w
		}
	}
}

func loopback(port int) string { return fmt.Sprintf("127.0.0.1:%d", port) }
func (m *replicaMember) checkHTTP(ctx context.Context) bool {
	if m.httpPort == 0 {
		return true
	}
	r, e := http.NewRequestWithContext(ctx, "GET", "http://"+loopback(m.httpPort)+"/health", nil)
	if e != nil {
		return false
	}
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(r)
	if e != nil {
		return false
	}
	res.Body.Close()
	return res.StatusCode == 200
}

// A shared dependency outage must not cause a restart storm. Only stop
// admitting work while the HTTP worker is unhealthy. Process exits are
// reconciled independently by the instance controller.
func (h *Host) monitorHTTP(a *loadedApp, m *replicaMember) {
	if m.httpPort == 0 {
		return
	}
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-a.pool.watch.Done():
				return
			case <-tick.C:
			}
			if !m.alive() {
				return
			}
			healthy := m.checkHTTP(a.pool.watch)
			h.mu.Lock()
			if h.apps[a.instanceID] != a || !slices.Contains(a.pool.members, m) {
				h.mu.Unlock()
				return
			}
			changed := m.unhealthy == healthy
			m.unhealthy = !healthy
			h.mu.Unlock()
			if changed {
				h.publishRegistration()
			}
		}
	}()
}

// Use a single stable loopback socket. Never retry failed writes. Long-lived
// streams are explicitly released on drain; the client resumes with its cursor.
func (p *workerPool) bind(h *Host, port int) error {
	if port == 0 {
		return nil
	}
	ln, e := net.Listen("tcp4", loopback(port))
	if e != nil {
		return e
	}
	p.server = &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		var selected *replicaMember
		var stream context.Context
		for i := 0; i < len(p.members); i++ {
			idx := int(p.cursor % uint64(len(p.members)))
			m := p.members[idx]
			p.cursor++
			if m.ready() && m.httpPort != 0 {
				selected = m
				stream = m.streamCtx
				selected.requests.Add(1)
				break
			}
		}
		h.mu.Unlock()
		if selected == nil {
			http.Error(w, "no ready replica", http.StatusServiceUnavailable)
			return
		}
		defer selected.requests.Add(-1)
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		target := &url.URL{Scheme: "http", Host: loopback(selected.httpPort)}
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.Transport = &http.Transport{DisableKeepAlives: true}
		proxy.FlushInterval = -1
		var release func() bool
		proxy.ModifyResponse = func(res *http.Response) error {
			if strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
				release = context.AfterFunc(stream, cancel)
			}
			return nil
		}
		defer func() {
			if release != nil {
				release()
			}
		}()
		proxy.ServeHTTP(w, r.WithContext(ctx))
	})}
	go p.server.Serve(ln)
	return nil
}

func (h *Host) launchReplica(ctx context.Context, i deviceInstance, spec *appSpec, settings map[string]any, tree string) (*replicaMember, error) {
	m := &replicaMember{id: protocol.ID("replica_"), tree: tree, restartID: i.Rollout.RestartID}
	child := context.WithValue(ctx, replicaKey{}, m.id)
	group, e := h.startApp(child, spec, settings, i.Name)
	if e != nil {
		return nil, e
	}
	m.group = group
	m.streamCtx, m.stopStreams = context.WithCancel(h.ctx)
	ok := false
	defer func() {
		if !ok {
			m.stopStreams()
			_ = stopApp(group)
		}
	}()
	if i.Rollout.HTTPPort == 0 {
		for _, w := range group.workers {
			if w.httpPort != 0 {
				return nil, errors.New("worker requires an explicit stable http_port")
			}
		}
	} else {
		for _, w := range group.workers {
			if w.httpPort == 0 {
				continue
			}
			if w.httpPort <= 0 || w.httpPort > 65535 || w.httpPort == i.Rollout.HTTPPort || m.httpPort != 0 {
				return nil, errors.New("invalid worker loopback endpoint")
			}
			m.httpPort = w.httpPort
		}
		if m.httpPort == 0 {
			return nil, errors.New("worker did not report http_port")
		}
	}
	until := time.Now().Add(time.Duration(i.Rollout.MinReadySeconds) * time.Second)
	for {
		if ctx.Err() != nil || h.ctx.Err() != nil || !m.alive() || !m.checkHTTP(ctx) {
			return nil, errors.New("candidate replica not ready")
		}
		if !time.Now().Before(until) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	ok = true
	return m, nil
}

func (h *Host) addReplica(a *loadedApp, m *replicaMember) error {
	h.mu.Lock()
	if h.closed || h.apps[a.instanceID] != a || !m.alive() {
		h.mu.Unlock()
		m.stopStreams()
		_ = stopApp(m.group)
		return errors.New("replica stopped during activation")
	}
	a.pool.members = append(a.pool.members, m)
	a.indexMembers()
	e := h.checkRegistrationLocked()
	if e != nil {
		a.pool.members = a.pool.members[:len(a.pool.members)-1]
		a.indexMembers()
	}
	h.mu.Unlock()
	if e != nil {
		m.stopStreams()
		_ = stopApp(m.group)
		return e
	}
	h.monitorHTTP(a, m)
	h.publishRegistration()
	return nil
}

// Check for pinned OIC invocations before removing a replica. No new calls may
// enter this member once draining is set, including calls through the proxy.
func (h *Host) removeReplica(ctx context.Context, a *loadedApp, m *replicaMember, minReady, timeout int) error {
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	h.mu.Lock()
	if !m.ready() {
		minReady = 0
	}
	m.draining = true
	if m.alive() && a.pool.ready() < minReady {
		m.draining = false
		h.mu.Unlock()
		return errors.New("insufficient healthy replicas to drain")
	}
	m.stopStreams()
	for {
		busy := m.requests.Load() > 0 || m.events.Load() > 0
		// Worker requests hold their active slot until the response has
		// actually been written back over stdin, including publish ACKs.
		for _, w := range m.group.workers {
			if w.alive.Load() && len(w.active) > 0 {
				busy = true
				break
			}
		}
		for _, r := range h.calls {
			if r.app == a && r.finished.IsZero() && r.worker != nil && a.pool.memberOf(r.worker) == m {
				busy = true
				break
			}
		}
		if ctx.Err() != nil || h.closed || (m.alive() && a.pool.ready() < minReady) || busy && time.Now().After(deadline) {
			m.draining = false
			m.streamCtx, m.stopStreams = context.WithCancel(h.ctx)
			h.mu.Unlock()
			return errors.New("replica drain cancelled, timed out or insufficient healthy members")
		}
		if !busy {
			break
		}
		h.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		h.mu.Lock()
	}
	a.pool.members = slices.DeleteFunc(a.pool.members, func(x *replicaMember) bool { return x == m })
	a.indexMembers()
	h.mu.Unlock()
	h.publishRegistration()
	return stopApp(m.group)
}

// A failed runtime is never assigned a new request. Replace it from the
// committed digest only, and serialize repair behind any in-progress rollout.
func (h *Host) watchPool(a *loadedApp) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-a.pool.watch.Done():
			return
		case <-t.C:
		}
		if !h.lifecycle.TryLock() {
			continue
		}
		h.mu.RLock()
		live := h.apps[a.instanceID] == a && !h.closed
		h.mu.RUnlock()
		if !live {
			h.lifecycle.Unlock()
			return
		}
		i := h.device.Instances[a.instanceID]
		pkg := h.device.Packages[i.Package]
		drift := len(a.pool.members) != i.Rollout.Replicas
		for _, m := range a.pool.members {
			if !m.alive() || m.tree != pkg.Tree || m.restartID != i.Rollout.RestartID {
				drift = true
			}
		}
		if drift {
			if h.verifyPackage(h.ctx, pkg) == nil {
				settings, _, _ := h.instanceSettings(i)
				if err := h.converge(h.ctx, a, i, a.spec, settings, pkg.Tree); err != nil {
					h.mu.Lock()
					h.lastError = fmt.Sprintf("repair %s: %v", i.Name, err)
					h.mu.Unlock()
				}
			}
		}
		h.lifecycle.Unlock()
	}
}

// A committed policy can outlive its dependencies (for example, PostgreSQL
// restarts more slowly than the host). There is no running pool to repair yet.
// A stop, reconfiguration or replacement invalidates the original revision.
func (h *Host) retryPoolRestore(id, revision, failure string) {
	for delay := time.Second; ; delay = min(30*time.Second, 2*delay) {
		select {
		case <-h.ctx.Done():
			return
		case <-time.After(delay):
		}
		h.lifecycle.Lock()
		i := h.device.Instances[id]
		h.mu.RLock()
		cancel := h.closed || h.apps[id] != nil || !i.Desired || i.Rollout == nil || i.Revision != revision
		h.mu.RUnlock()
		if cancel {
			h.lifecycle.Unlock()
			return
		}
		_, err := h.startDevice(h.ctx, i)
		h.mu.Lock()
		if err != nil {
			failure = fmt.Sprintf("restore %s: %v", id, err)
			h.lastError = failure
		} else if h.lastError == failure {
			h.lastError = ""
		}
		h.mu.Unlock()
		h.lifecycle.Unlock()
		if err == nil {
			return
		}
	}
}
