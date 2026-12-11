package gus

import (
	"errors"
	"math/rand"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/elazarl/goproxy"
	"github.com/sirupsen/logrus"

	"github.com/wrfly/gus-proxy/config"
	"github.com/wrfly/gus-proxy/db"
	"github.com/wrfly/gus-proxy/proxy"
	"github.com/wrfly/gus-proxy/utils"
)

// GusProxy is the HTTP proxy handler interface exposed by Gustavo.
type GusProxy http.Handler

// Gustavo is the main proxy router that dispatches each request to an upstream proxy.
type Gustavo struct {
	proxyHosts  func() []*proxy.Host
	directProxy *goproxy.ProxyHttpServer
	noProxyList []*net.IPNet

	scheduler string // round_robin / random / ping
	randomUA  bool
	localDNS  bool
	dnsDB     *db.DNS
	next      atomic.Uint64
}

func extractHost(r *http.Request) string {
	target := r.URL.Host
	if target == "" {
		target = r.Host
	}
	if host, _, err := net.SplitHostPort(target); err == nil {
		return host
	}
	if strings.HasPrefix(target, "[") && strings.HasSuffix(target, "]") {
		return target[1 : len(target)-1]
	}
	return target
}

func (gs *Gustavo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	logrus.Debugf("request: %v", r.URL)
	if r.Body != nil {
		defer r.Body.Close()
	}

	var hostIP string
	if gs.localDNS && gs.dnsDB != nil {
		// Rebuild request destination with a resolved IPv4 from local DNS cache.
		var resolvedHost string
		hostIP, resolvedHost = gs.dnsDB.SelectIP(r.Host)
		r.URL.Host = resolvedHost
	} else {
		hostIP = extractHost(r)
	}
	if gs.randomUA {
		r.Header.Set("User-Agent", utils.RandomUA())
	}

	if gs.notProxyThisHost(hostIP) {
		logrus.Debugf("do not proxy this IP(%s), goto to direct", hostIP)
		gs.directProxy.ServeHTTP(w, r)
		return
	}

	selectedProxy := gs.SelectProxy()
	if selectedProxy != nil {
		logrus.Debugf("use proxy: %s", selectedProxy.Addr)
		selectedProxy.ServeHTTP(w, r)
		if w.Header().Get("PROXY_CODE") == "500" {
			selectedProxy.SetAvailable(false)
			logrus.Errorf("proxy [%s] is down", selectedProxy.Addr)
		}
		return
	}

	// When there is no proxy available, connect to the target directly.
	logrus.Error("no proxy available, direct connect")
	gs.directProxy.ServeHTTP(w, r)
}

func (gs *Gustavo) availableHosts() []*proxy.Host {
	hosts := gs.proxyHosts()
	if len(hosts) == 0 {
		return nil
	}
	available := make([]*proxy.Host, 0, len(hosts))
	for _, h := range hosts {
		if h != nil && h.IsAvailable() {
			available = append(available, h)
		}
	}
	return available
}

// SelectProxy returns a proxy according to the configured scheduler.
func (gs *Gustavo) SelectProxy() *proxy.Host {
	hosts := gs.availableHosts()
	if len(hosts) == 0 {
		return nil
	}

	switch gs.scheduler {
	case proxy.RR:
		return gs.roundRobin(hosts)
	case proxy.RANDOM:
		return gs.randomProxy(hosts)
	case proxy.PING:
		return gs.pingProxy(hosts)
	default:
		return gs.roundRobin(hosts)
	}
}

func (gs *Gustavo) roundRobin(hosts []*proxy.Host) *proxy.Host {
	idx := gs.next.Add(1) - 1
	return hosts[idx%uint64(len(hosts))]
}

func (gs *Gustavo) randomProxy(hosts []*proxy.Host) *proxy.Host {
	return hosts[rand.Intn(len(hosts))]
}

func (gs *Gustavo) pingProxy(hosts []*proxy.Host) *proxy.Host {
	sorted := make([]*proxy.Host, len(hosts))
	copy(sorted, hosts)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Ping() < sorted[j].Ping()
	})

	// Pick randomly from the fastest 1/3 proxies (or all when <= 3).
	topN := len(sorted)
	if topN > 3 {
		topN = topN / 3
	}
	return sorted[rand.Intn(topN)]
}

func (gs *Gustavo) notProxyThisHost(host string) bool {
	target := net.ParseIP(host)
	if target == nil {
		return false
	}
	for _, n := range gs.noProxyList {
		if n.Contains(target) {
			logrus.Debugf("no proxy %s %s", n, target)
			return true
		}
	}
	return false
}

// New creates a new Gustavo proxy handler from conf and optional dnsDB.
// dnsDB is only required when conf.LocalDNS is true.
func New(conf *config.Config, dnsDB *db.DNS) (GusProxy, error) {
	logrus.Debug("init proxy")
	if conf == nil {
		return nil, errors.New("config is nil")
	}
	if conf.LocalDNS && dnsDB == nil {
		return nil, errors.New("DNS DB is nil")
	}
	if len(conf.ProxyHosts()) == 0 {
		return nil, errors.New("no available proxy to use")
	}
	return &Gustavo{
		proxyHosts:  conf.ProxyHosts,
		scheduler:   conf.Scheduler,
		noProxyList: conf.NoProxyCIDR,
		dnsDB:       dnsDB,
		localDNS:    conf.LocalDNS,
		randomUA:    conf.RandomUA,
		directProxy: goproxy.NewProxyHttpServer(),
	}, nil
}
