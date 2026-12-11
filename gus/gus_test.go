package gus

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elazarl/goproxy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wrfly/gus-proxy/config"
	"github.com/wrfly/gus-proxy/db"
	"github.com/wrfly/gus-proxy/proxy"
)

func makeTestProxies(pings ...float32) []*proxy.Host {
	hosts := make([]*proxy.Host, 0, len(pings))
	for i, p := range pings {
		h := &proxy.Host{
			Addr: fmt.Sprintf("http://proxy-%d.test:8080", i),
		}
		h.SetPing(p)
		h.SetAvailable(true)
		hosts = append(hosts, h)
	}
	return hosts
}

func TestNewValidation(t *testing.T) {
	dnsDB, err := db.New(filepath.Join(t.TempDir(), "gus.db"))
	require.NoError(t, err)
	defer dnsDB.Close()

	_, err = New(nil, dnsDB)
	assert.Error(t, err)

	_, err = New(&config.Config{LocalDNS: true}, nil)
	assert.Error(t, err)

	_, err = New(&config.Config{}, dnsDB)
	assert.Error(t, err)

	// When LocalDNS is false (default), dnsDB may be nil as long as proxies exist.
	ipCheckSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintln(w, "203.0.113.88")
	}))
	defer ipCheckSrv.Close()
	proxyFile := filepath.Join(t.TempDir(), "proxies.txt")
	require.NoError(t, os.WriteFile(proxyFile, []byte("direct://0.0.0.0\n"), 0600))

	conf := &config.Config{
		ListenAddr:    "127.0.0.1:0",
		ProxyFilePath: proxyFile,
		ProxyCheckURL: ipCheckSrv.URL,
		Scheduler:     proxy.RR,
	}
	require.NoError(t, conf.Validate())
	conf.UpdateProxies()
	require.Len(t, conf.ProxyHosts(), 1)

	h, err := New(conf, nil)
	require.NoError(t, err)
	assert.NotNil(t, h)

	conf.LocalDNS = true
	_, err = New(conf, nil)
	assert.Error(t, err)
}

func TestSchedulers(t *testing.T) {
	t.Run("round robin", func(t *testing.T) {
		hosts := makeTestProxies(10, 20, 30)
		g := &Gustavo{
			proxyHosts: func() []*proxy.Host { return hosts },
			scheduler:  proxy.RR,
		}

		assert.Equal(t, hosts[0], g.SelectProxy())
		assert.Equal(t, hosts[1], g.SelectProxy())
		assert.Equal(t, hosts[2], g.SelectProxy())
		assert.Equal(t, hosts[0], g.SelectProxy())

		// Marking a host unavailable excludes it immediately.
		hosts[1].SetAvailable(false)
		for i := 0; i < 6; i++ {
			sel := g.SelectProxy()
			assert.NotEqual(t, hosts[1], sel)
		}

		// Concurrent round-robin safety.
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				assert.NotNil(t, g.SelectProxy())
			}()
		}
		wg.Wait()
	})

	t.Run("random", func(t *testing.T) {
		hosts := makeTestProxies(10, 20, 30)
		g := &Gustavo{
			proxyHosts: func() []*proxy.Host { return hosts },
			scheduler:  proxy.RANDOM,
		}
		seen := make(map[string]bool)
		for i := 0; i < 30; i++ {
			sel := g.SelectProxy()
			require.NotNil(t, sel)
			seen[sel.Addr] = true
		}
		assert.Greater(t, len(seen), 1)
	})

	t.Run("ping selects from fastest third without mutating input", func(t *testing.T) {
		hosts := makeTestProxies(90, 50, 10, 80, 20, 70, 30, 60, 40)
		origFirst := hosts[0]

		g := &Gustavo{
			proxyHosts: func() []*proxy.Host { return hosts },
			scheduler:  proxy.PING,
		}

		fastestAddrs := map[string]bool{
			hosts[2].Addr: true, // ping 10
			hosts[4].Addr: true, // ping 20
			hosts[6].Addr: true, // ping 30
		}
		for i := 0; i < 30; i++ {
			sel := g.SelectProxy()
			require.NotNil(t, sel)
			assert.True(t, fastestAddrs[sel.Addr], "expected one of top 3 fastest proxies, got %s (ping=%.1f)", sel.Addr, sel.Ping())
		}
		// Original slice order must be preserved.
		assert.Equal(t, origFirst, hosts[0])
	})

	t.Run("empty hosts returns nil", func(t *testing.T) {
		g := &Gustavo{
			proxyHosts: func() []*proxy.Host { return nil },
			scheduler:  proxy.RR,
		}
		assert.Nil(t, g.SelectProxy())
	})
}

func TestNotProxyThisHost(t *testing.T) {
	_, cidr4, err := net.ParseCIDR("10.0.0.0/8")
	require.NoError(t, err)
	_, cidr6, err := net.ParseCIDR("::1/128")
	require.NoError(t, err)

	g := &Gustavo{noProxyList: []*net.IPNet{cidr4, cidr6}}
	assert.True(t, g.notProxyThisHost("10.1.2.3"))
	assert.True(t, g.notProxyThisHost("::1"))
	assert.False(t, g.notProxyThisHost("192.168.1.1"))
	assert.False(t, g.notProxyThisHost("2001:db8::1"))
	assert.False(t, g.notProxyThisHost("not-an-ip"))
}

func TestExtractHost(t *testing.T) {
	tests := []struct {
		name    string
		urlHost string
		reqHost string
		want    string
	}{
		{"ipv4 with port", "127.0.0.1:8080", "127.0.0.1:8080", "127.0.0.1"},
		{"ipv4 without port", "127.0.0.1", "127.0.0.1", "127.0.0.1"},
		{"ipv6 with port", "[::1]:8080", "[::1]:8080", "::1"},
		{"ipv6 without port", "[::1]", "[::1]", "::1"},
		{"domain with port", "example.com:443", "example.com:443", "example.com"},
		{"domain without port", "example.com", "example.com", "example.com"},
		{"fallback to req.Host", "", "10.0.0.1:80", "10.0.0.1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := &http.Request{
				Host: tc.reqHost,
				URL:  &url.URL{Host: tc.urlHost},
			}
			assert.Equal(t, tc.want, extractHost(req))
		})
	}
}

// startRecordingSocks5Proxy starts a SOCKS5 server that records every requested
// (atyp, host, port) and redirects non-healthcheck requests to redirectAddr.
func startRecordingSocks5Proxy(t *testing.T, checkHostPort, redirectAddr string) (string, func() []string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	var (
		mu       sync.Mutex
		recorded []string
	)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				hdr := make([]byte, 2)
				if _, err := io.ReadFull(c, hdr); err != nil || hdr[0] != 0x05 {
					return
				}
				methods := make([]byte, hdr[1])
				if _, err := io.ReadFull(c, methods); err != nil {
					return
				}
				_, _ = c.Write([]byte{0x05, 0x00})

				req := make([]byte, 4)
				if _, err := io.ReadFull(c, req); err != nil || req[0] != 0x05 || req[1] != 0x01 {
					return
				}
				atyp := req[3]
				var host string
				switch atyp {
				case 0x01: // IPv4
					ip := make([]byte, 4)
					if _, err := io.ReadFull(c, ip); err != nil {
						return
					}
					host = net.IP(ip).String()
				case 0x03: // Domain
					l := make([]byte, 1)
					if _, err := io.ReadFull(c, l); err != nil {
						return
					}
					d := make([]byte, l[0])
					if _, err := io.ReadFull(c, d); err != nil {
						return
					}
					host = string(d)
				case 0x04: // IPv6
					ip := make([]byte, 16)
					if _, err := io.ReadFull(c, ip); err != nil {
						return
					}
					host = net.IP(ip).String()
				default:
					return
				}
				pbuf := make([]byte, 2)
				if _, err := io.ReadFull(c, pbuf); err != nil {
					return
				}
				port := binary.BigEndian.Uint16(pbuf)
				target := net.JoinHostPort(host, strconv.Itoa(int(port)))

				dialTarget := target
				if target != checkHostPort {
					mu.Lock()
					recorded = append(recorded, fmt.Sprintf("atyp=%d:%s", atyp, target))
					mu.Unlock()
					dialTarget = redirectAddr
				}

				rc, err := net.Dial("tcp", dialTarget)
				if err != nil {
					_, _ = c.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
					return
				}
				defer rc.Close()

				_, _ = c.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
				go func() {
					_, _ = io.Copy(rc, c)
				}()
				_, _ = io.Copy(c, rc)
			}(conn)
		}
	}()

	getRecorded := func() []string {
		mu.Lock()
		defer mu.Unlock()
		cp := make([]string, len(recorded))
		copy(cp, recorded)
		return cp
	}
	return ln.Addr().String(), getRecorded, func() { _ = ln.Close() }
}

func TestGustavoDomainPassthroughByDefault(t *testing.T) {
	backendSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "host=%s", r.Host)
	}))
	defer backendSrv.Close()

	ipCheckSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintln(w, "203.0.113.99")
	}))
	defer ipCheckSrv.Close()
	proxy.SetLocalIP("198.51.100.1")

	socksAddr, getRecorded, closeSocks := startRecordingSocks5Proxy(
		t,
		ipCheckSrv.Listener.Addr().String(),
		backendSrv.Listener.Addr().String(),
	)
	defer closeSocks()

	proxyFile := filepath.Join(t.TempDir(), "proxies.txt")
	require.NoError(t, os.WriteFile(proxyFile, []byte("socks5://"+socksAddr+"\n"), 0600))

	_, loopbackCIDR, err := net.ParseCIDR("127.0.0.1/32")
	require.NoError(t, err)

	conf := &config.Config{
		ListenAddr:    "127.0.0.1:0",
		ProxyFilePath: proxyFile,
		ProxyCheckURL: ipCheckSrv.URL,
		Scheduler:     proxy.RR,
		NoProxyCIDR:   []*net.IPNet{loopbackCIDR},
		// LocalDNS intentionally left false (default).
	}
	require.NoError(t, conf.Validate())
	conf.UpdateProxies()
	require.Len(t, conf.ProxyHosts(), 1)

	handler, err := New(conf, nil)
	require.NoError(t, err)

	gusSrv := httptest.NewServer(handler)
	defer gusSrv.Close()

	gusURL, err := url.Parse(gusSrv.URL)
	require.NoError(t, err)

	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(gusURL)},
		Timeout:   5 * time.Second,
	}

	// 1. Plain HTTP to a domain that does not exist locally must be passed as ATYP=3 (domain) to SOCKS5.
	resp, err := client.Get("http://ipv6-only.invalid/hello")
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "host=ipv6-only.invalid", string(body))

	// 2. HTTPS CONNECT must also preserve the domain name when dialing SOCKS5.
	conn, err := net.DialTimeout("tcp", gusSrv.Listener.Addr().String(), 3*time.Second)
	require.NoError(t, err)
	defer conn.Close()
	_, err = fmt.Fprintf(conn, "CONNECT ipv6-connect.invalid:443 HTTP/1.1\r\nHost: ipv6-connect.invalid:443\r\n\r\n")
	require.NoError(t, err)
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	require.NoError(t, err)
	assert.Contains(t, statusLine, "200")
	// Drain CONNECT response headers.
	for {
		line, err := br.ReadString('\n')
		require.NoError(t, err)
		if line == "\r\n" {
			break
		}
	}
	// Send an HTTP request inside the tunnel to verify connectivity to redirected backend.
	_, err = fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: ipv6-connect.invalid\r\nConnection: close\r\n\r\n")
	require.NoError(t, err)
	tunnelResp, err := io.ReadAll(br)
	require.NoError(t, err)
	assert.Contains(t, string(tunnelResp), "host=ipv6-connect.invalid")

	assert.Equal(t, []string{
		"atyp=3:ipv6-only.invalid:80",
		"atyp=3:ipv6-connect.invalid:443",
	}, getRecorded())

	// 3. Literal IP matching NoProxyCIDR must bypass SOCKS5 and go direct.
	directResp, err := client.Get(backendSrv.URL + "/")
	require.NoError(t, err)
	directResp.Body.Close()
	assert.Equal(t, http.StatusOK, directResp.StatusCode)
	assert.Len(t, getRecorded(), 2, "literal IP in NoProxyCIDR must bypass upstream SOCKS5 proxy")
}

func TestGustavoLocalDNSEnabled(t *testing.T) {
	backendSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "resolved-ok")
	}))
	defer backendSrv.Close()
	_, backendPort, err := net.SplitHostPort(backendSrv.Listener.Addr().String())
	require.NoError(t, err)

	ipCheckSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintln(w, "203.0.113.77")
	}))
	defer ipCheckSrv.Close()
	proxy.SetLocalIP("198.51.100.1")

	socksAddr, getRecorded, closeSocks := startRecordingSocks5Proxy(
		t,
		ipCheckSrv.Listener.Addr().String(),
		backendSrv.Listener.Addr().String(),
	)
	defer closeSocks()

	proxyFile := filepath.Join(t.TempDir(), "proxies.txt")
	require.NoError(t, os.WriteFile(proxyFile, []byte("socks5://"+socksAddr+"\n"), 0600))

	conf := &config.Config{
		ListenAddr:    "127.0.0.1:0",
		ProxyFilePath: proxyFile,
		ProxyCheckURL: ipCheckSrv.URL,
		Scheduler:     proxy.RR,
		LocalDNS:      true,
	}
	require.NoError(t, conf.Validate())
	conf.UpdateProxies()
	require.Len(t, conf.ProxyHosts(), 1)

	dnsDB, err := db.New(filepath.Join(t.TempDir(), "local-dns.db"))
	require.NoError(t, err)
	defer dnsDB.Close()
	dnsDB.SetLookupFunc(func(domain string) ([]string, error) {
		if domain == "local-rewrite.invalid" {
			return []string{"127.0.0.1"}, nil
		}
		return nil, fmt.Errorf("unexpected domain %s", domain)
	})

	handler, err := New(conf, dnsDB)
	require.NoError(t, err)
	gusSrv := httptest.NewServer(handler)
	defer gusSrv.Close()

	gusURL, _ := url.Parse(gusSrv.URL)
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(gusURL)},
		Timeout:   5 * time.Second,
	}

	resp, err := client.Get("http://local-rewrite.invalid:" + backendPort + "/")
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "resolved-ok", string(body))
	assert.Equal(t, []string{"atyp=1:127.0.0.1:" + backendPort}, getRecorded(),
		"with --local-dns enabled, domain should be rewritten to IPv4 before dialing upstream proxy")
}

func TestGustavoEndToEnd(t *testing.T) {
	// Mock target backend that echoes User-Agent and upstream proxy header.
	var backendHits atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backendHits.Add(1)
		w.Header().Set("X-Seen-UA", r.Header.Get("User-Agent"))
		w.Header().Set("X-Seen-Proxy", r.Header.Get("X-Upstream-Proxy"))
		_, _ = fmt.Fprintln(w, "ok")
	}))
	defer targetSrv.Close()

	// Mock IP check server for proxy health checks.
	ipCheckSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintln(w, "203.0.113.88")
	}))
	defer ipCheckSrv.Close()
	proxy.SetLocalIP("198.51.100.1")

	// Start two upstream HTTP proxies that tag forwarded requests.
	var p1Hits, p2Hits atomic.Int32
	newTaggedProxy := func(name string, counter *atomic.Int32) *httptest.Server {
		gp := goproxy.NewProxyHttpServer()
		gp.OnRequest().DoFunc(func(req *http.Request, ctx *goproxy.ProxyCtx) (*http.Request, *http.Response) {
			if req.URL.Host != ipCheckSrv.Listener.Addr().String() {
				counter.Add(1)
				req.Header.Set("X-Upstream-Proxy", name)
			}
			return req, nil
		})
		return httptest.NewServer(gp)
	}
	up1 := newTaggedProxy("proxy-1", &p1Hits)
	defer up1.Close()
	up2 := newTaggedProxy("proxy-2", &p2Hits)
	defer up2.Close()

	proxyFile := filepath.Join(t.TempDir(), "proxies.txt")
	require.NoError(t, os.WriteFile(proxyFile, []byte(up1.URL+"\n"+up2.URL+"\n"), 0600))

	conf := &config.Config{
		ListenPort:    "0",
		ProxyFilePath: proxyFile,
		ProxyCheckURL: ipCheckSrv.URL,
		Scheduler:     proxy.RR,
		RandomUA:      true,
	}
	require.NoError(t, conf.Validate())
	conf.UpdateProxies()
	require.Len(t, conf.ProxyHosts(), 2)

	dnsDB, err := db.New(filepath.Join(t.TempDir(), "gus.db"))
	require.NoError(t, err)
	defer dnsDB.Close()

	handler, err := New(conf, dnsDB)
	require.NoError(t, err)

	gusSrv := httptest.NewServer(handler)
	defer gusSrv.Close()

	gusURL, err := url.Parse(gusSrv.URL)
	require.NoError(t, err)

	client := &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyURL(gusURL),
		},
		Timeout: 5 * time.Second,
	}

	// Send 6 concurrent requests and verify both proxies are used and UA is randomized.
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		uas = make(map[string]bool)
	)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequest(http.MethodGet, targetSrv.URL+"/", nil)
			require.NoError(t, err)
			req.Header.Set("User-Agent", "original-test-ua")

			resp, err := client.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()

			assert.Equal(t, http.StatusOK, resp.StatusCode)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.Equal(t, "ok", strings.TrimSpace(string(body)))

			seenUA := resp.Header.Get("X-Seen-UA")
			assert.NotEqual(t, "original-test-ua", seenUA)
			mu.Lock()
			uas[seenUA] = true
			mu.Unlock()
		}()
	}
	wg.Wait()

	assert.Equal(t, int32(3), p1Hits.Load(), "proxy-1 should handle half of round-robin requests")
	assert.Equal(t, int32(3), p2Hits.Load(), "proxy-2 should handle half of round-robin requests")
	assert.Equal(t, int32(6), backendHits.Load())
	assert.NotEmpty(t, uas)

	// Request matching NoProxyCIDR bypasses upstream proxies directly.
	_, loopbackCIDR, err := net.ParseCIDR("127.0.0.1/32")
	require.NoError(t, err)
	conf.NoProxyCIDR = []*net.IPNet{loopbackCIDR}

	directHandler, err := New(conf, dnsDB)
	require.NoError(t, err)
	directGusSrv := httptest.NewServer(directHandler)
	defer directGusSrv.Close()

	directGusURL, _ := url.Parse(directGusSrv.URL)
	directClient := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(directGusURL)},
		Timeout:   5 * time.Second,
	}
	resp, err := directClient.Get(targetSrv.URL + "/")
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Empty(t, resp.Header.Get("X-Seen-Proxy"), "NoProxyCIDR host must bypass upstream proxies")
}

func TestGustavoLiveIPKfdMe(t *testing.T) {
	proxyFile := filepath.Join(t.TempDir(), "proxies.txt")
	require.NoError(t, os.WriteFile(proxyFile, []byte("direct://0.0.0.0\n"), 0600))

	conf := &config.Config{
		ListenPort:    "0",
		ProxyFilePath: proxyFile,
		Scheduler:     proxy.RR,
		RandomUA:      true,
	}
	require.NoError(t, conf.Validate())
	conf.UpdateProxies()
	if len(conf.ProxyHosts()) == 0 {
		t.Skipf("live external endpoint %s unavailable in this environment", proxy.DefaultCheckURL)
	}

	dnsDB, err := db.New(filepath.Join(t.TempDir(), "gus-live.db"))
	require.NoError(t, err)
	defer dnsDB.Close()

	handler, err := New(conf, dnsDB)
	require.NoError(t, err)

	gusSrv := httptest.NewServer(handler)
	defer gusSrv.Close()

	gusURL, _ := url.Parse(gusSrv.URL)
	clnt := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(gusURL)},
		Timeout:   5 * time.Second,
	}

	resp, err := clnt.Get("http://ip.kfd.me")
	if err != nil {
		t.Skipf("live request to http://ip.kfd.me failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Skipf("live request to http://ip.kfd.me returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	ip := strings.TrimSpace(string(body))
	assert.NotNil(t, net.ParseIP(ip), "expected valid IP from http://ip.kfd.me, got %q", ip)
}
