package main

import (
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wrfly/gus-proxy/config"
)

func TestCLIFlags(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		conf := &config.Config{NoProxyCIDR: make([]*net.IPNet, 0)}
		var got *config.Config
		app := newApp(conf, func(c *config.Config) error {
			got = c
			return nil
		})
		require.NoError(t, app.Run([]string{"gus-proxy"}))
		require.NotNil(t, got)
		assert.Equal(t, config.DefaultListenAddr, got.ListenAddr)
		assert.Equal(t, "127.0.0.1:8080", got.ResolvedListenAddr())
		assert.False(t, got.LocalDNS)
	})

	t.Run("listen aliases and local-dns", func(t *testing.T) {
		cases := []struct {
			args       []string
			wantListen string
			wantDNS    bool
		}{
			{[]string{"gus-proxy", "--listen", "127.0.0.1:18080"}, "127.0.0.1:18080", false},
			{[]string{"gus-proxy", "-l", "0.0.0.0:9090"}, "0.0.0.0:9090", false},
			{[]string{"gus-proxy", "--listen-addr", "[::1]:8080"}, "[::1]:8080", false},
			{[]string{"gus-proxy", "--listen", "9090"}, "127.0.0.1:9090", false},
			{[]string{"gus-proxy", "--local-dns"}, "127.0.0.1:8080", true},
		}
		for _, tc := range cases {
			conf := &config.Config{NoProxyCIDR: make([]*net.IPNet, 0)}
			var got *config.Config
			app := newApp(conf, func(c *config.Config) error {
				got = c
				return nil
			})
			require.NoError(t, app.Run(tc.args))
			require.NotNil(t, got)
			assert.Equal(t, tc.wantListen, got.ResolvedListenAddr(), "args=%v", tc.args)
			assert.Equal(t, tc.wantDNS, got.LocalDNS, "args=%v", tc.args)
		}
	})
}
