package config

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/wrfly/gus-proxy/proxy"
	"github.com/wrfly/gus-proxy/utils"
)

// DefaultListenAddr is the default TCP address gus-proxy binds to.
// It binds loopback by default to avoid exposing an open proxy publicly.
const DefaultListenAddr = "127.0.0.1:8080"

// Config holds runtime configuration and manages the active proxy pool.
type Config struct {
	Debug               bool
	ProxyFilePath       string
	ProxyCheckURL       string
	NoProxyCIDR         []*net.IPNet
	Scheduler           string
	ListenAddr          string
	ListenPort          string // deprecated: kept for backward compatibility; normalized to 127.0.0.1:<port>
	DebugPort           string
	RandomUA            bool
	LocalDNS            bool
	ProxyUpdateInterval int
	DBFilePath          string

	proxyHostsHash      string
	proxyAliveHash      string
	proxyFilePathIsURL  bool
	proxyHosts          proxy.Hosts
	availableProxyHosts proxy.Hosts

	httpClient *http.Client
	m          sync.Mutex
}

func (c *Config) client() *http.Client {
	if c.httpClient != nil {
		return c.httpClient
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (c *Config) checkURL() string {
	if c.ProxyCheckURL != "" {
		return c.ProxyCheckURL
	}
	return proxy.DefaultCheckURL
}

// ResolvedListenAddr returns the normalized TCP listen address.
// Precedence: ListenAddr > ListenPort > DefaultListenAddr.
// A bare port number (e.g. "8080") is bound to 127.0.0.1 to avoid exposing an open proxy.
func (c *Config) ResolvedListenAddr() string {
	raw := strings.TrimSpace(c.ListenAddr)
	if raw == "" {
		raw = strings.TrimSpace(c.ListenPort)
	}
	if raw == "" {
		return DefaultListenAddr
	}
	if port, err := strconv.Atoi(raw); err == nil && port >= 0 && port <= 65535 {
		return net.JoinHostPort("127.0.0.1", raw)
	}
	return raw
}

// Validate checks configuration values and ensures the proxy source and listen address are usable.
func (c *Config) Validate() error {
	logrus.Debugf("get proxyfile [%s]", c.ProxyFilePath)
	c.proxyFilePathIsURL = false
	if _, err := os.Stat(c.ProxyFilePath); err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("stat proxyfile %s error: %w", c.ProxyFilePath, err)
		}
		resp, err := c.client().Get(c.ProxyFilePath)
		if err != nil {
			return fmt.Errorf("get host %s error: %w", c.ProxyFilePath, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("Hostfile [%s] not found (status %d)", c.ProxyFilePath, resp.StatusCode)
		}
		c.proxyFilePathIsURL = true
	}

	switch c.Scheduler {
	case proxy.RR, proxy.RANDOM, proxy.PING:
	default:
		return fmt.Errorf("unknown scheduler: %s", c.Scheduler)
	}

	// Verify the listen address is valid and can be bound.
	listenAddr := c.ResolvedListenAddr()
	if _, _, err := net.SplitHostPort(listenAddr); err != nil {
		return fmt.Errorf("invalid listen address %q: %w", listenAddr, err)
	}
	l, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("bind address %s error: %w", listenAddr, err)
	}
	l.Close()

	logrus.Debug("validate ok")
	return nil
}

// loadHosts reads proxy URLs from file or remote URL and initializes newly added hosts.
func (c *Config) loadHosts() error {
	var (
		proxyfile io.ReadCloser
		newHosts  []string
		err       error
	)

	if c.proxyFilePathIsURL {
		resp, err := c.client().Get(c.ProxyFilePath)
		if err != nil {
			return fmt.Errorf("get host %s error: %w", c.ProxyFilePath, err)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return fmt.Errorf("get host %s bad status: %d", c.ProxyFilePath, resp.StatusCode)
		}
		proxyfile = resp.Body
	} else {
		proxyfile, err = os.Open(c.ProxyFilePath)
		if err != nil {
			return err
		}
	}
	defer proxyfile.Close()

	seen := make(map[string]struct{})
	s := bufio.NewScanner(proxyfile)
	for s.Scan() {
		target := strings.TrimSpace(strings.ToValidUTF8(s.Text(), ""))
		if target == "" || strings.HasPrefix(target, "#") {
			continue
		}

		logrus.Debugf("validate proxy format: %s", target)
		proxyline, err := url.Parse(target)
		if err != nil {
			logrus.Error(err)
			continue
		}
		if !proxyline.IsAbs() {
			logrus.Errorf("bad proxy: %s, not absolute", target)
			continue
		}
		if _, dup := seen[target]; dup {
			continue
		}
		seen[target] = struct{}{}
		newHosts = append(newHosts, target)
	}
	if err := s.Err(); err != nil {
		return fmt.Errorf("read hosts error: %w", err)
	}

	newHash := utils.HashSlice(newHosts)
	c.m.Lock()
	if c.proxyHostsHash == newHash {
		c.m.Unlock()
		return nil
	}
	c.proxyHostsHash = newHash
	c.m.Unlock()

	logrus.Infof("loading %d proxies", len(newHosts))

	existing := make(map[string]*proxy.Host)
	for _, ph := range c.proxyHosts.Hosts() {
		existing[ph.Addr] = ph
	}

	var (
		loaded     proxy.Hosts
		newProxyWG sync.WaitGroup
		limit      = make(chan struct{}, 200)
		badProxy   uint32
		checkURL   = c.checkURL()
	)
	for _, host := range newHosts {
		if old, ok := existing[host]; ok {
			old.CheckURL = checkURL
			loaded.Add(old)
			continue
		}
		newProxyWG.Add(1)
		limit <- struct{}{}
		go func(addr string) {
			defer func() {
				newProxyWG.Done()
				<-limit
			}()

			proxyhost := &proxy.Host{
				Addr:     addr,
				CheckURL: checkURL,
			}
			if err := proxyhost.Init(); err != nil {
				logrus.Error(err)
				atomic.AddUint32(&badProxy, 1)
			} else {
				loaded.Add(proxyhost)
			}
		}(host)
	}
	newProxyWG.Wait()

	loadedHosts := loaded.Hosts()
	logrus.Warnf("load %d dead proxies", badProxy)
	logrus.Infof("load %d alive proxies", len(loadedHosts))
	c.proxyHosts.Replace(loadedHosts)

	return nil
}

// UpdateProxies reloads hosts if changed, checks each proxy's availability,
// and refreshes the available proxy pool.
func (c *Config) UpdateProxies() {
	if err := c.loadHosts(); err != nil {
		logrus.Errorf("load proxy error: %s", err)
		return
	}

	hosts := c.proxyHosts.Hosts()
	totalNum := int32(len(hosts))
	if totalNum == 0 {
		logrus.Warn("no proxies loaded")
		c.availableProxyHosts.Replace(nil)
		return
	}

	var (
		wg             sync.WaitGroup
		availableProxy int32
		limit          = make(chan struct{}, 1000)
	)
	for _, host := range hosts {
		limit <- struct{}{}
		wg.Add(1)
		go func(h *proxy.Host) {
			defer func() {
				wg.Done()
				<-limit
			}()
			if err := h.CheckAvailable(); err == nil {
				atomic.AddInt32(&availableProxy, 1)
			}
			logrus.Debugf("proxy: %s, Available: %t", h.Addr, h.IsAvailable())
		}(host)
	}
	wg.Wait()

	// Must remain in this order (small to big).
	switch {
	case availableProxy*4 <= totalNum:
		logrus.Errorf("not enough available proxies, available: [%d] total: [%d]",
			availableProxy, totalNum)
	case availableProxy*2 <= totalNum:
		logrus.Warnf("half of the proxies was down, available: [%d] total: [%d]",
			availableProxy, totalNum)
	}

	available := make([]*proxy.Host, 0, availableProxy)
	availableAddrs := make([]string, 0, availableProxy)
	for _, ph := range hosts {
		if ph.IsAvailable() {
			available = append(available, ph)
			availableAddrs = append(availableAddrs, ph.Addr)
		}
	}

	aliveHash := utils.HashSlice(availableAddrs)
	c.m.Lock()
	if c.proxyAliveHash == aliveHash {
		c.m.Unlock()
		logrus.Debug("alive proxy not changed, continue updating")
		return
	}
	c.proxyAliveHash = aliveHash
	c.m.Unlock()

	c.availableProxyHosts.Replace(available)
	logrus.Infof("update %d available proxies", len(available))
}

// ProxyHosts returns a snapshot of all currently available proxy hosts.
func (c *Config) ProxyHosts() []*proxy.Host {
	return c.availableProxyHosts.Hosts()
}
