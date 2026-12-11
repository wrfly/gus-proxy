package config

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/elazarl/goproxy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wrfly/gus-proxy/proxy"
)

func TestConfigValidate(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "proxies.txt")
	require.NoError(t, os.WriteFile(tmpFile, []byte("direct://0.0.0.0\n"), 0600))

	t.Run("valid local file", func(t *testing.T) {
		c := Config{
			ProxyFilePath: tmpFile,
			Scheduler:     proxy.PING,
			ListenPort:    "0",
		}
		require.NoError(t, c.Validate())
		assert.False(t, c.proxyFilePathIsURL)
	})

	t.Run("valid remote url", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprintln(w, "direct://0.0.0.0")
		}))
		defer srv.Close()

		c := Config{
			ProxyFilePath: srv.URL,
			Scheduler:     proxy.RR,
			ListenPort:    "0",
		}
		require.NoError(t, c.Validate())
		assert.True(t, c.proxyFilePathIsURL)
	})

	t.Run("remote url 404", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		defer srv.Close()

		c := Config{
			ProxyFilePath: srv.URL,
			Scheduler:     proxy.RR,
			ListenPort:    "0",
		}
		assert.Error(t, c.Validate())
	})

	t.Run("unknown scheduler", func(t *testing.T) {
		c := Config{
			ProxyFilePath: tmpFile,
			Scheduler:     "unknown",
			ListenPort:    "0",
		}
		assert.Error(t, c.Validate())
	})

	t.Run("occupied listen port", func(t *testing.T) {
		ln, err := net.Listen("tcp4", "0.0.0.0:0")
		require.NoError(t, err)
		defer ln.Close()
		_, port, _ := net.SplitHostPort(ln.Addr().String())

		c := Config{
			ProxyFilePath: tmpFile,
			Scheduler:     proxy.RANDOM,
			ListenPort:    port,
		}
		assert.Error(t, c.Validate())
	})

	t.Run("custom listen addr ipv4 loopback", func(t *testing.T) {
		c := Config{
			ProxyFilePath: tmpFile,
			Scheduler:     proxy.RR,
			ListenAddr:    "127.0.0.1:0",
		}
		require.NoError(t, c.Validate())
	})

	t.Run("custom listen addr ipv6 loopback", func(t *testing.T) {
		ln, err := net.Listen("tcp6", "[::1]:0")
		if err != nil {
			t.Skipf("IPv6 loopback unavailable: %v", err)
		}
		ln.Close()

		c := Config{
			ProxyFilePath: tmpFile,
			Scheduler:     proxy.RR,
			ListenAddr:    "[::1]:0",
		}
		require.NoError(t, c.Validate())
	})

	t.Run("invalid listen addr", func(t *testing.T) {
		for _, bad := range []string{"127.0.0.1", "not-a-valid-addr", "127.0.0.1:99999"} {
			c := Config{
				ProxyFilePath: tmpFile,
				Scheduler:     proxy.RR,
				ListenAddr:    bad,
			}
			assert.Error(t, c.Validate(), "expected error for listen addr %q", bad)
		}
	})

	t.Run("occupied custom listen addr", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer ln.Close()

		c := Config{
			ProxyFilePath: tmpFile,
			Scheduler:     proxy.RR,
			ListenAddr:    ln.Addr().String(),
		}
		assert.Error(t, c.Validate())
	})
}

func TestResolvedListenAddr(t *testing.T) {
	tests := []struct {
		name       string
		listenAddr string
		listenPort string
		want       string
	}{
		{name: "empty defaults to loopback 8080", want: DefaultListenAddr},
		{name: "bare ListenAddr port binds loopback", listenAddr: "9090", want: "127.0.0.1:9090"},
		{name: "legacy ListenPort binds loopback", listenPort: "8088", want: "127.0.0.1:8088"},
		{name: "ListenAddr overrides ListenPort", listenAddr: "0.0.0.0:8080", listenPort: "9090", want: "0.0.0.0:8080"},
		{name: "explicit loopback ip:port", listenAddr: "127.0.0.1:18080", want: "127.0.0.1:18080"},
		{name: "wildcard colon port", listenAddr: ":8080", want: ":8080"},
		{name: "ipv6 loopback", listenAddr: "[::1]:8080", want: "[::1]:8080"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{ListenAddr: tc.listenAddr, ListenPort: tc.listenPort}
			assert.Equal(t, tc.want, cfg.ResolvedListenAddr())
		})
	}
}

func TestConfigLoadAndUpdateProxies(t *testing.T) {
	ipSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintln(w, "203.0.113.55")
	}))
	defer ipSrv.Close()
	proxy.SetLocalIP("198.51.100.1")

	httpProxy1 := httptest.NewServer(goproxy.NewProxyHttpServer())
	defer httpProxy1.Close()

	httpProxy2 := httptest.NewServer(goproxy.NewProxyHttpServer())
	defer httpProxy2.Close()

	proxyFile := filepath.Join(t.TempDir(), "proxies.txt")
	content := fmt.Sprintf(`
# comment line
%s
%s
not-a-valid-url
http://127.0.0.1:1
direct://0.0.0.0
`, httpProxy1.URL, httpProxy1.URL) // intentional duplicate
	require.NoError(t, os.WriteFile(proxyFile, []byte(content), 0600))

	c := Config{
		ProxyFilePath: proxyFile,
		ProxyCheckURL: ipSrv.URL,
		Scheduler:     proxy.RR,
		ListenPort:    "0",
	}
	require.NoError(t, c.Validate())

	c.UpdateProxies()
	hosts := c.ProxyHosts()
	require.Len(t, hosts, 2)

	// Capture pointer to httpProxy1 to verify reload reuses existing Host instance.
	var firstProxy1 *proxy.Host
	for _, h := range hosts {
		if h.Addr == httpProxy1.URL {
			firstProxy1 = h
		}
	}
	require.NotNil(t, firstProxy1)

	// Add a second proxy and reload.
	updatedContent := fmt.Sprintf("%s\n%s\ndirect://0.0.0.0\n", httpProxy1.URL, httpProxy2.URL)
	require.NoError(t, os.WriteFile(proxyFile, []byte(updatedContent), 0600))

	c.UpdateProxies()
	hosts = c.ProxyHosts()
	require.Len(t, hosts, 3)

	var reusedProxy1 *proxy.Host
	for _, h := range hosts {
		if h.Addr == httpProxy1.URL {
			reusedProxy1 = h
		}
	}
	assert.Same(t, firstProxy1, reusedProxy1, "unchanged proxy host should be reused across reloads")

	// Empty proxy file clears available pool safely.
	require.NoError(t, os.WriteFile(proxyFile, []byte("# empty\n"), 0600))
	c.UpdateProxies()
	assert.Empty(t, c.ProxyHosts())
}

func TestConfigRemoteReload(t *testing.T) {
	ipSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintln(w, "203.0.113.66")
	}))
	defer ipSrv.Close()

	listSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintln(w, "direct://0.0.0.0")
	}))
	defer listSrv.Close()

	c := Config{
		ProxyFilePath: listSrv.URL,
		ProxyCheckURL: ipSrv.URL,
		Scheduler:     proxy.RR,
		ListenPort:    "0",
	}
	require.NoError(t, c.Validate())
	c.UpdateProxies()
	require.Len(t, c.ProxyHosts(), 1)
	assert.Equal(t, "direct://0.0.0.0", c.ProxyHosts()[0].Addr)
}
