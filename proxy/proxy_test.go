package proxy

import (
	"bufio"
	"crypto/md5"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/elazarl/goproxy"
	"github.com/shadowsocks/go-shadowsocks2/shadowaead"
	"github.com/shadowsocks/go-shadowsocks2/socks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/proxy"
)

func startMockIPServer(t *testing.T, ip string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintln(w, ip)
	}))
}

func startMockHTTPProxy(t *testing.T, expectedUser, expectedPass string) *httptest.Server {
	t.Helper()
	gp := goproxy.NewProxyHttpServer()
	if expectedUser != "" || expectedPass != "" {
		wantAuth := "Basic " + basicAuth(expectedUser, expectedPass)
		gp.OnRequest().DoFunc(func(req *http.Request, ctx *goproxy.ProxyCtx) (*http.Request, *http.Response) {
			if req.Header.Get(AuthHeader) != wantAuth {
				return req, goproxy.NewResponse(req, goproxy.ContentTypeText, http.StatusProxyAuthRequired, "auth required")
			}
			return req, nil
		})
	}
	return httptest.NewServer(gp)
}

func startMockSocks5Proxy(t *testing.T, user, pass string) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	requireAuth := user != "" || pass != ""

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				// Greeting: VER(1) NMETHODS(1) METHODS(n)
				hdr := make([]byte, 2)
				if _, err := io.ReadFull(c, hdr); err != nil || hdr[0] != 0x05 {
					return
				}
				methods := make([]byte, hdr[1])
				if _, err := io.ReadFull(c, methods); err != nil {
					return
				}

				if requireAuth {
					_, _ = c.Write([]byte{0x05, 0x02})
					// Username/password subnegotiation (RFC 1929).
					uhdr := make([]byte, 2)
					if _, err := io.ReadFull(c, uhdr); err != nil {
						return
					}
					ubuf := make([]byte, uhdr[1])
					if _, err := io.ReadFull(c, ubuf); err != nil {
						return
					}
					plen := make([]byte, 1)
					if _, err := io.ReadFull(c, plen); err != nil {
						return
					}
					pbuf := make([]byte, plen[0])
					if _, err := io.ReadFull(c, pbuf); err != nil {
						return
					}
					if string(ubuf) != user || string(pbuf) != pass {
						_, _ = c.Write([]byte{0x01, 0x01})
						return
					}
					_, _ = c.Write([]byte{0x01, 0x00})
				} else {
					_, _ = c.Write([]byte{0x05, 0x00})
				}

				// Request: VER(1) CMD(1) RSV(1) ATYP(1) ...
				req := make([]byte, 4)
				if _, err := io.ReadFull(c, req); err != nil || req[0] != 0x05 || req[1] != 0x01 {
					return
				}
				var host string
				switch req[3] {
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
				default:
					return
				}
				pbuf := make([]byte, 2)
				if _, err := io.ReadFull(c, pbuf); err != nil {
					return
				}
				port := binary.BigEndian.Uint16(pbuf)

				rc, err := net.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(int(port))))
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

	return ln.Addr().String(), func() { _ = ln.Close() }
}

func startMockSocks4ForwardProxy(t *testing.T) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				hdr := make([]byte, 8)
				if _, err := io.ReadFull(c, hdr); err != nil {
					return
				}
				r := bufio.NewReader(c)
				if _, err := r.ReadBytes(0); err != nil {
					return
				}
				port := binary.BigEndian.Uint16(hdr[2:4])
				ip := net.IPv4(hdr[4], hdr[5], hdr[6], hdr[7]).String()

				rc, err := net.Dial("tcp", net.JoinHostPort(ip, strconv.Itoa(int(port))))
				if err != nil {
					_, _ = c.Write([]byte{0x00, 0x5b, 0, 0, 0, 0, 0, 0})
					return
				}
				defer rc.Close()

				_, _ = c.Write([]byte{0x00, 0x5a, hdr[2], hdr[3], hdr[4], hdr[5], hdr[6], hdr[7]})
				go func() {
					_, _ = io.Copy(rc, r)
				}()
				_, _ = io.Copy(c, rc)
			}(conn)
		}
	}()

	return ln.Addr().String(), func() { _ = ln.Close() }
}

func ssKDF(password string, keyLen int) []byte {
	var b, prev []byte
	h := md5.New()
	for len(b) < keyLen {
		h.Write(prev)
		h.Write([]byte(password))
		b = h.Sum(b)
		prev = b[len(b)-h.Size():]
		h.Reset()
	}
	return b[:keyLen]
}

func startMockSSForwardProxy(t *testing.T, password string) (string, func()) {
	t.Helper()
	ciph, err := shadowaead.Chacha20Poly1305(ssKDF(password, 32))
	require.NoError(t, err)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				rxSalt := make([]byte, ciph.SaltSize())
				if _, err := io.ReadFull(c, rxSalt); err != nil {
					return
				}
				dec, err := ciph.Decrypter(rxSalt)
				if err != nil {
					return
				}
				sr := shadowaead.NewReader(c, dec)

				tgt, err := socks.ReadAddr(sr)
				if err != nil {
					return
				}
				rc, err := net.Dial("tcp", tgt.String())
				if err != nil {
					return
				}
				defer rc.Close()

				txSalt := make([]byte, ciph.SaltSize())
				if _, err := io.ReadFull(rand.Reader, txSalt); err != nil {
					return
				}
				enc, err := ciph.Encrypter(txSalt)
				if err != nil {
					return
				}
				if _, err := c.Write(txSalt); err != nil {
					return
				}
				sw := shadowaead.NewWriter(c, enc)

				go func() {
					_, _ = io.Copy(rc, sr)
				}()
				_, _ = io.Copy(sw, rc)
			}(conn)
		}
	}()

	return ln.Addr().String(), func() { _ = ln.Close() }
}

func TestHTTPProxy(t *testing.T) {
	ipSrv := startMockIPServer(t, "203.0.113.10")
	defer ipSrv.Close()

	SetLocalIP("198.51.100.1")

	t.Run("no auth", func(t *testing.T) {
		httpProxy := startMockHTTPProxy(t, "", "")
		defer httpProxy.Close()

		h := &Host{Addr: httpProxy.URL, CheckURL: ipSrv.URL}
		require.NoError(t, h.Init())
		assert.Equal(t, HTTP, h.Type)

		require.NoError(t, h.CheckAvailable())
		assert.True(t, h.IsAvailable())
		assert.GreaterOrEqual(t, h.Ping(), float32(0))
	})

	t.Run("with basic auth", func(t *testing.T) {
		httpProxy := startMockHTTPProxy(t, "alice", "secret")
		defer httpProxy.Close()

		addr := fmt.Sprintf("http://alice:secret@%s", httpProxy.Listener.Addr().String())
		h := &Host{Addr: addr, CheckURL: ipSrv.URL}
		require.NoError(t, h.Init())
		assert.Equal(t, proxy.Auth{User: "alice", Password: "secret"}, h.Auth)
		require.NoError(t, h.CheckAvailable())
		assert.True(t, h.IsAvailable())

		// Verify ServeHTTP injects Proxy-Authorization header when forwarding.
		frontend := httptest.NewServer(h)
		defer frontend.Close()

		cli := &http.Client{
			Transport: &http.Transport{
				Proxy: func(req *http.Request) (*url.URL, error) {
					return url.Parse(frontend.URL)
				},
			},
		}
		resp, err := cli.Get(ipSrv.URL)
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	})

	t.Run("same local IP rejected", func(t *testing.T) {
		sameIPSrv := startMockIPServer(t, "198.51.100.1")
		defer sameIPSrv.Close()

		httpProxy := startMockHTTPProxy(t, "", "")
		defer httpProxy.Close()

		h := &Host{Addr: httpProxy.URL, CheckURL: sameIPSrv.URL}
		require.NoError(t, h.Init())
		err := h.CheckAvailable()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "same IP")
		assert.False(t, h.IsAvailable())
	})

	t.Run("trims whitespace for IPv6 and same-IP comparison", func(t *testing.T) {
		SetLocalIP("  198.51.100.1\r\n")
		defer SetLocalIP("198.51.100.1")

		sameWithSpaceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("  198.51.100.1 \r\n"))
		}))
		defer sameWithSpaceSrv.Close()

		httpProxy := startMockHTTPProxy(t, "", "")
		defer httpProxy.Close()

		h := &Host{Addr: httpProxy.URL, CheckURL: sameWithSpaceSrv.URL}
		require.NoError(t, h.Init())
		err := h.CheckAvailable()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "same IP")

		ipv6Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(" \t2402:4e00:1234::1\r\n"))
		}))
		defer ipv6Srv.Close()

		h.CheckURL = ipv6Srv.URL
		require.NoError(t, h.CheckAvailable())
		assert.True(t, h.IsAvailable())
	})

	t.Run("empty IP response rejected", func(t *testing.T) {
		emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("   \r\n"))
		}))
		defer emptySrv.Close()

		httpProxy := startMockHTTPProxy(t, "", "")
		defer httpProxy.Close()

		h := &Host{Addr: httpProxy.URL, CheckURL: emptySrv.URL}
		require.NoError(t, h.Init())
		err := h.CheckAvailable()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "empty IP")
		assert.False(t, h.IsAvailable())
	})
}

func TestCheckAvailableTimeout(t *testing.T) {
	assert.Equal(t, 8*time.Second, DefaultCheckTimeout)
	SetLocalIP("198.51.100.1")

	t.Run("tolerates slow >3s residential proxy under default 8s timeout", func(t *testing.T) {
		slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(3200 * time.Millisecond)
			_, _ = w.Write([]byte("203.0.113.200\n"))
		}))
		defer slowSrv.Close()

		httpProxy := startMockHTTPProxy(t, "", "")
		defer httpProxy.Close()

		h := &Host{Addr: httpProxy.URL, CheckURL: slowSrv.URL}
		require.NoError(t, h.Init())
		require.NoError(t, h.CheckAvailable())
		assert.True(t, h.IsAvailable())
		assert.GreaterOrEqual(t, h.Ping(), float32(3000))
	})

	t.Run("fails when exceeding configured check timeout", func(t *testing.T) {
		slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(300 * time.Millisecond):
				_, _ = w.Write([]byte("203.0.113.201\n"))
			case <-r.Context().Done():
			}
		}))
		defer slowSrv.Close()

		httpProxy := startMockHTTPProxy(t, "", "")
		defer httpProxy.Close()

		h := &Host{
			Addr:         httpProxy.URL,
			CheckURL:     slowSrv.URL,
			CheckTimeout: 80 * time.Millisecond,
		}
		require.NoError(t, h.Init())
		err := h.CheckAvailable()
		require.Error(t, err)
		assert.False(t, h.IsAvailable())
	})
}

func TestSocks5Proxy(t *testing.T) {
	ipSrv := startMockIPServer(t, "203.0.113.20")
	defer ipSrv.Close()
	SetLocalIP("198.51.100.1")

	t.Run("no auth", func(t *testing.T) {
		addr, closeSrv := startMockSocks5Proxy(t, "", "")
		defer closeSrv()

		h := &Host{Addr: "socks5://" + addr, CheckURL: ipSrv.URL}
		require.NoError(t, h.Init())
		assert.Equal(t, SOCKS5, h.Type)
		require.NoError(t, h.CheckAvailable())
		assert.True(t, h.IsAvailable())
	})

	t.Run("with auth", func(t *testing.T) {
		addr, closeSrv := startMockSocks5Proxy(t, "bob", "pass123")
		defer closeSrv()

		h := &Host{Addr: "socks5://bob:pass123@" + addr, CheckURL: ipSrv.URL}
		require.NoError(t, h.Init())
		require.NoError(t, h.CheckAvailable())
		assert.True(t, h.IsAvailable())
	})
}

func TestSocks4AndShadowsocksProxy(t *testing.T) {
	ipSrv := startMockIPServer(t, "203.0.113.30")
	defer ipSrv.Close()
	SetLocalIP("198.51.100.1")

	t.Run("socks4", func(t *testing.T) {
		addr, closeSrv := startMockSocks4ForwardProxy(t)
		defer closeSrv()

		h := &Host{Addr: "socks4://" + addr, CheckURL: ipSrv.URL}
		require.NoError(t, h.Init())
		assert.Equal(t, SOCKS4, h.Type)
		require.NoError(t, h.CheckAvailable())
		assert.True(t, h.IsAvailable())
	})

	t.Run("shadowsocks", func(t *testing.T) {
		addr, closeSrv := startMockSSForwardProxy(t, "sspass")
		defer closeSrv()

		h := &Host{Addr: "ss://AEAD_CHACHA20_POLY1305:sspass@" + addr, CheckURL: ipSrv.URL}
		require.NoError(t, h.Init())
		assert.Equal(t, Shadowsocks, h.Type)
		require.NoError(t, h.CheckAvailable())
		assert.True(t, h.IsAvailable())
	})
}

func TestDirectProxy(t *testing.T) {
	assert.Equal(t, "http://ip.kfd.me", DefaultCheckURL)

	ipSrv := startMockIPServer(t, "198.51.100.1")
	defer ipSrv.Close()
	SetLocalIP("198.51.100.1")

	// Direct proxy is allowed even when returned IP equals local IP.
	h := &Host{Addr: "direct://0.0.0.0", CheckURL: ipSrv.URL}
	require.NoError(t, h.Init())
	assert.Equal(t, DIRECT, h.Type)

	require.NoError(t, h.CheckAvailable())
	assert.True(t, h.IsAvailable())
	assert.GreaterOrEqual(t, h.Ping(), float32(0))
}

func TestDirectLiveIPCheck(t *testing.T) {
	h := &Host{Addr: "direct://0.0.0.0"}
	require.NoError(t, h.Init())
	if err := h.CheckAvailable(); err != nil {
		t.Skipf("live external endpoint %s unavailable in this environment: %v", DefaultCheckURL, err)
	}
	assert.True(t, h.IsAvailable())
	assert.Greater(t, h.Ping(), float32(0))
}

func TestInitProxyErrors(t *testing.T) {
	t.Run("unknown protocol", func(t *testing.T) {
		// Listen on local port so TCP dial succeeds and protocol validation runs.
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer ln.Close()

		h := &Host{Addr: "ftp://" + ln.Addr().String()}
		err = h.Init()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unknown protocol")
	})

	t.Run("non-absolute url", func(t *testing.T) {
		h := &Host{Addr: "127.0.0.1:8080"}
		assert.Error(t, h.Init())
	})

	t.Run("unreachable host", func(t *testing.T) {
		h := &Host{Addr: "http://127.0.0.1:1"}
		assert.Error(t, h.Init())
	})
}

func TestHostsThreadSafety(t *testing.T) {
	var hs Hosts
	assert.Equal(t, int32(0), hs.Len())
	assert.Nil(t, hs.Host(0))
	assert.Nil(t, hs.Host(-1))

	h1 := &Host{Addr: "direct://0.0.0.0"}
	h2 := &Host{Addr: "http://127.0.0.1:8080"}
	hs.Add(h1)
	hs.Add(h2)

	assert.Equal(t, int32(2), hs.Len())
	assert.Equal(t, h1, hs.Host(0))
	assert.Equal(t, h2, hs.Host(1))
	assert.Nil(t, hs.Host(2))

	// Snapshot slice mutation must not affect internal storage.
	snap := hs.Hosts()
	snap[0] = nil
	assert.Equal(t, h1, hs.Host(0))

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hs.Replace([]*Host{h1, h2})
			_ = hs.Hosts()
			_ = hs.Len()
			_ = hs.Host(0)
			_ = hs.Host(99)
		}()
	}
	wg.Wait()
}

func TestSplitURL(t *testing.T) {
	tests := []struct {
		raw    string
		scheme string
		host   string
		user   string
		pass   string
	}{
		{"http://localhost:8080", "http", "localhost:8080", "", ""},
		{"http://u:p@localhost:8080", "http", "localhost:8080", "u", "p"},
		{"SOCKS5://localhost:8080", "socks5", "localhost:8080", "", ""},
		{"socks5://user:pass@localhost:8080", "socks5", "localhost:8080", "user", "pass"},
		{"https://onlyuser@localhost:8080", "https", "localhost:8080", "onlyuser", ""},
	}
	for _, tc := range tests {
		_, auth, scheme, hostAndPort, err := splitURL(tc.raw)
		require.NoError(t, err)
		assert.Equal(t, tc.scheme, scheme)
		assert.Equal(t, tc.host, hostAndPort)
		assert.Equal(t, tc.user, auth.User)
		assert.Equal(t, tc.pass, auth.Password)
	}
}
