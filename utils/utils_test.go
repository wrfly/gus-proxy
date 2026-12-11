package utils

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPing(t *testing.T) {
	assert.Equal(t, float32(10), Ping("127.0.0.1"))
}

func TestRandomUA(t *testing.T) {
	seen := make(map[string]struct{})
	for i := 0; i < 50; i++ {
		ua := RandomUA()
		assert.NotEmpty(t, ua)
		seen[ua] = struct{}{}
	}
	assert.Greater(t, len(seen), 1, "expected multiple distinct user agents")
}

func TestHashSlice(t *testing.T) {
	orig := []string{"c", "a", "b"}
	h1 := HashSlice(orig)
	// Must not mutate input slice.
	assert.Equal(t, []string{"c", "a", "b"}, orig)

	// Order-independent and deterministic.
	assert.Equal(t, h1, HashSlice([]string{"a", "b", "c"}))
	assert.Equal(t, 32, len(h1), "expected MD5 hex digest")

	// Different elements produce different hashes.
	assert.NotEqual(t, h1, HashSlice([]string{"a", "b", "c", "d"}))
	// Delimiter prevents concatenation collisions.
	assert.NotEqual(t, HashSlice([]string{"ab", "c"}), HashSlice([]string{"a", "bc"}))
}

func TestPublicIPFrom(t *testing.T) {
	assert.Equal(t, 8*time.Second, DefaultIPCheckTimeout)

	t.Run("success trims whitespace", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(" 203.0.113.42 \n"))
		}))
		defer srv.Close()

		ip, err := PublicIPFrom(srv.URL, srv.Client())
		require.NoError(t, err)
		assert.Equal(t, "203.0.113.42", ip)
	})

	t.Run("non-200 status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		_, err := PublicIPFrom(srv.URL, srv.Client())
		assert.Error(t, err)
	})

	t.Run("unreachable server", func(t *testing.T) {
		_, err := PublicIPFrom("http://127.0.0.1:1", nil)
		assert.Error(t, err)
	})
}

func TestPublicIPDefaultURL(t *testing.T) {
	assert.Equal(t, "http://ip.kfd.me", DefaultIPCheckURL)

	ip, err := PublicIP()
	if err != nil {
		t.Skipf("live external endpoint %s unavailable in this environment: %v", DefaultIPCheckURL, err)
	}
	assert.NotNil(t, net.ParseIP(ip), "expected valid IP from %s, got %q", DefaultIPCheckURL, ip)
}

func TestLookupHost(t *testing.T) {
	t.Run("literal ipv4", func(t *testing.T) {
		ips, err := LookupHost("127.0.0.1")
		require.NoError(t, err)
		assert.Equal(t, []string{"127.0.0.1"}, ips)
	})

	t.Run("literal ipv6 rejected", func(t *testing.T) {
		_, err := LookupHost("::1")
		assert.Error(t, err)
	})

	t.Run("resolve ip.kfd.me", func(t *testing.T) {
		ips, err := LookupHost("ip.kfd.me")
		require.NoError(t, err)
		assert.NotEmpty(t, ips)
		for _, ip := range ips {
			assert.NotNil(t, net.ParseIP(ip).To4())
		}
	})
}
