package proxy

import (
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/elazarl/goproxy"
	"github.com/sirupsen/logrus"
	"golang.org/x/net/proxy"

	"github.com/wrfly/gus-proxy/utils"
)

// DefaultCheckURL is the default endpoint used to check proxy availability.
const DefaultCheckURL = utils.DefaultIPCheckURL

// DefaultCheckTimeout is the default timeout used for proxy availability checks.
const DefaultCheckTimeout = utils.DefaultIPCheckTimeout

var (
	localIPMu sync.RWMutex
	localIP   string
)

// LocalIP returns the cached local public IP address.
func LocalIP() string {
	localIPMu.RLock()
	defer localIPMu.RUnlock()
	return localIP
}

// SetLocalIP sets the cached local public IP address.
func SetLocalIP(ip string) {
	localIPMu.Lock()
	localIP = strings.TrimSpace(ip)
	localIPMu.Unlock()
}

// ResolveLocalIP fetches and caches the current host's public IP from checkURL
// (defaulting to DefaultCheckURL when empty).
func ResolveLocalIP(checkURL string) (string, error) {
	if checkURL == "" {
		checkURL = DefaultCheckURL
	}
	ip, err := utils.PublicIPFrom(checkURL, nil)
	if err != nil {
		return "", err
	}
	SetLocalIP(ip)
	return ip, nil
}

// Hosts manages a thread-safe collection of proxy hosts.
type Hosts struct {
	hosts []*Host
	m     sync.RWMutex
}

// Add appends a proxy host to the collection.
func (h *Hosts) Add(p *Host) {
	h.m.Lock()
	h.hosts = append(h.hosts, p)
	h.m.Unlock()
}

// Replace atomically replaces all stored proxy hosts.
func (h *Hosts) Replace(hosts []*Host) {
	cp := make([]*Host, len(hosts))
	copy(cp, hosts)
	h.m.Lock()
	h.hosts = cp
	h.m.Unlock()
}

// Hosts returns a snapshot copy of all stored proxy hosts.
func (h *Hosts) Hosts() []*Host {
	h.m.RLock()
	defer h.m.RUnlock()
	cp := make([]*Host, len(h.hosts))
	copy(cp, h.hosts)
	return cp
}

// Len returns the number of stored proxy hosts.
func (h *Hosts) Len() int32 {
	h.m.RLock()
	defer h.m.RUnlock()
	return int32(len(h.hosts))
}

// Host returns the proxy host at index i, or nil if out of range.
func (h *Hosts) Host(i int) *Host {
	h.m.RLock()
	defer h.m.RUnlock()
	if i < 0 || i >= len(h.hosts) {
		return nil
	}
	return h.hosts[i]
}

// Host defines an upstream proxy server.
type Host struct {
	Type         string // http, https, socks4, socks5, ss, or direct
	Addr         string // e.g. socks5://127.0.0.1:1080
	Auth         proxy.Auth
	CheckURL     string        // optional override; defaults to DefaultCheckURL
	CheckTimeout time.Duration // optional override; defaults to DefaultCheckTimeout

	available atomic.Bool
	pingBits  atomic.Uint32

	u     *url.URL
	proxy *goproxy.ProxyHttpServer
}

// IsAvailable reports whether the proxy is currently marked available.
func (host *Host) IsAvailable() bool {
	return host.available.Load()
}

// SetAvailable updates the proxy availability flag safely across goroutines.
func (host *Host) SetAvailable(v bool) {
	host.available.Store(v)
}

// Ping returns the last measured round-trip latency in milliseconds.
func (host *Host) Ping() float32 {
	return math.Float32frombits(host.pingBits.Load())
}

// SetPing sets the round-trip latency in milliseconds safely across goroutines.
func (host *Host) SetPing(ms float32) {
	host.pingBits.Store(math.Float32bits(ms))
}

// ServeHTTP forwards the HTTP request through this proxy host.
func (host *Host) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host.proxy.ServeHTTP(w, r)
}

// Init parses the proxy address, checks TCP reachability for non-direct proxies,
// and initializes the underlying goproxy handler.
func (host *Host) Init() error {
	logrus.Debugf("init proxy [%s]", host.Addr)
	u, err := url.Parse(host.Addr)
	if err != nil {
		return err
	}
	if !u.IsAbs() {
		return fmt.Errorf("invalid proxy url [%s]: not absolute", host.Addr)
	}
	host.u = u

	if u.Scheme != DIRECT {
		conn, err := net.DialTimeout("tcp", u.Host, 3*time.Second)
		if err != nil {
			return err
		}
		conn.Close()
	}

	return initGoProxy(host)
}

// CheckAvailable verifies proxy connectivity by requesting CheckURL (defaulting to
// http://ip.kfd.me), ensures non-direct proxies do not expose the local public IP,
// and records the response latency.
func (host *Host) CheckAvailable() error {
	logrus.Debugf("check [%s] available", host.Addr)

	checkURL := host.CheckURL
	if checkURL == "" {
		checkURL = DefaultCheckURL
	}

	timeout := host.CheckTimeout
	if timeout <= 0 {
		timeout = DefaultCheckTimeout
	}

	cli := &http.Client{Timeout: timeout}
	if host.proxy != nil {
		cli.Transport = host.proxy.Tr
	}
	defer cli.CloseIdleConnections()

	start := time.Now()
	ip, err := utils.PublicIPFrom(checkURL, cli)
	if err != nil {
		host.SetAvailable(false)
		return fmt.Errorf("request failed: %w", err)
	}
	ip = strings.TrimSpace(ip)
	if ip == "" {
		host.SetAvailable(false)
		return fmt.Errorf("empty IP response from %s", checkURL)
	}
	latencyMs := float32(time.Since(start).Microseconds()) / 1000.0

	logrus.Debugf("proxy [%s] got IP %s (%.2fms)", host.Addr, ip, latencyMs)
	if host.Type != DIRECT {
		curLocalIP := strings.TrimSpace(LocalIP())
		if curLocalIP == "" {
			if resolved, rerr := ResolveLocalIP(checkURL); rerr == nil {
				curLocalIP = strings.TrimSpace(resolved)
			} else {
				logrus.Debugf("failed to resolve local IP: %v", rerr)
			}
		}
		if curLocalIP != "" && ip == curLocalIP {
			host.SetAvailable(false)
			return fmt.Errorf("bad proxy [%s], same IP", host.Addr)
		}
	}

	host.SetPing(latencyMs)
	host.SetAvailable(true)
	return nil
}
