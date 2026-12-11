package db

import (
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDNSDB(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "gus.db")

	dnsDB, err := New(dbPath)
	require.NoError(t, err)

	require.NoError(t, dnsDB.setDNS("ip.kfd.me", []string{"8.8.8.8", "1.1.1.2"}))

	t.Run("query hit", func(t *testing.T) {
		ips := dnsDB.query("ip.kfd.me")
		assert.Equal(t, []string{"8.8.8.8", "1.1.1.2"}, ips)
	})

	t.Run("query miss", func(t *testing.T) {
		assert.Nil(t, dnsDB.query("nonexistent.invalid"))
	})

	// Close and reopen to verify persistence and idempotent bucket creation.
	require.NoError(t, dnsDB.Close())

	dnsDB, err = New(dbPath)
	require.NoError(t, err)
	defer dnsDB.Close()

	assert.Equal(t, []string{"8.8.8.8", "1.1.1.2"}, dnsDB.query("ip.kfd.me"))
}

func TestSelectIP(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "select.db")
	dnsDB, err := New(dbPath)
	require.NoError(t, err)
	defer dnsDB.Close()

	var lookupCalls atomic.Int32
	dnsDB.SetLookupFunc(func(domain string) ([]string, error) {
		lookupCalls.Add(1)
		switch domain {
		case "multi.example":
			return []string{"192.0.2.1", "192.0.2.2"}, nil
		case "empty.example":
			return nil, nil
		default:
			return nil, errors.New("lookup failed")
		}
	})

	t.Run("default port and caching", func(t *testing.T) {
		host, hostPort := dnsDB.SelectIP("multi.example")
		assert.Contains(t, []string{"192.0.2.1", "192.0.2.2"}, host)
		assert.Equal(t, host+":80", hostPort)
		assert.Equal(t, int32(1), lookupCalls.Load())

		// Second call should hit cache without calling lookup again.
		host2, hostPort2 := dnsDB.SelectIP("multi.example:8080")
		assert.Contains(t, []string{"192.0.2.1", "192.0.2.2"}, host2)
		assert.Equal(t, host2+":8080", hostPort2)
		assert.Equal(t, int32(1), lookupCalls.Load())
	})

	t.Run("lookup error falls back to loopback", func(t *testing.T) {
		host, hostPort := dnsDB.SelectIP("bad.example:443")
		assert.Equal(t, "127.0.0.1", host)
		assert.Equal(t, "127.0.0.1:443", hostPort)
	})

	t.Run("empty result falls back safely without panic", func(t *testing.T) {
		host, hostPort := dnsDB.SelectIP("empty.example")
		assert.Equal(t, "127.0.0.1", host)
		assert.Equal(t, "127.0.0.1:80", hostPort)
	})

	t.Run("concurrent access", func(t *testing.T) {
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				host, _ := dnsDB.SelectIP("multi.example:80")
				assert.Contains(t, []string{"192.0.2.1", "192.0.2.2"}, host)
			}()
		}
		wg.Wait()
	})
}
