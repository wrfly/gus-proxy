package socks4

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/proxy"
)

func startMockSocks4Server(t *testing.T, replyCode byte, echo bool) (string, func()) {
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
				// Read SOCKS4 header: VER(1) CMD(1) PORT(2) IP(4) + USERID\0
				hdr := make([]byte, 8)
				if _, err := io.ReadFull(c, hdr); err != nil {
					return
				}
				r := bufio.NewReader(c)
				if _, err := r.ReadBytes(0); err != nil {
					return
				}

				if hdr[0] != socks_version || hdr[1] != socks_connect {
					_, _ = c.Write([]byte{0x00, access_rejected, 0, 0, 0, 0, 0, 0})
					return
				}

				port := binary.BigEndian.Uint16(hdr[2:4])
				ip := net.IPv4(hdr[4], hdr[5], hdr[6], hdr[7])
				_, _ = c.Write([]byte{0x00, replyCode, hdr[2], hdr[3], hdr[4], hdr[5], hdr[6], hdr[7]})

				if replyCode != access_granted {
					return
				}
				if echo {
					_, _ = io.Copy(c, r)
					return
				}

				target := net.JoinHostPort(ip.String(), net.JoinHostPort("", "")[1:])
				_ = target
				_ = port
			}(conn)
		}
	}()

	return ln.Addr().String(), func() { _ = ln.Close() }
}

func TestDialSuccessAndFromURL(t *testing.T) {
	addr, closeSrv := startMockSocks4Server(t, access_granted, true)
	defer closeSrv()

	u, err := url.Parse("socks4://" + addr)
	require.NoError(t, err)

	d, err := proxy.FromURL(u, proxy.Direct)
	require.NoError(t, err)

	c, err := d.Dial("tcp", "127.0.0.1:8080")
	require.NoError(t, err)
	defer c.Close()

	payload := []byte("hello socks4")
	_, err = c.Write(payload)
	require.NoError(t, err)

	buf := make([]byte, len(payload))
	_, err = io.ReadFull(c, buf)
	require.NoError(t, err)
	assert.True(t, bytes.Equal(payload, buf))
}

func TestDialErrors(t *testing.T) {
	t.Run("rejected", func(t *testing.T) {
		addr, closeSrv := startMockSocks4Server(t, access_rejected, false)
		defer closeSrv()

		u, _ := url.Parse("socks4://" + addr)
		s := &socks4{url: u, dialer: proxy.Direct}
		_, err := s.Dial("tcp", "127.0.0.1:80")
		require.Error(t, err)
		assert.Contains(t, err.Error(), ErrConnRejected)
	})

	t.Run("ident required", func(t *testing.T) {
		addr, closeSrv := startMockSocks4Server(t, access_identd_required, false)
		defer closeSrv()

		u, _ := url.Parse("socks4://" + addr)
		s := &socks4{url: u, dialer: proxy.Direct}
		_, err := s.Dial("tcp", "127.0.0.1:80")
		require.Error(t, err)
		assert.Contains(t, err.Error(), ErrIdentRequired)
	})

	t.Run("unsupported network", func(t *testing.T) {
		u, _ := url.Parse("socks4://127.0.0.1:1080")
		s := &socks4{url: u, dialer: proxy.Direct}
		_, err := s.Dial("udp", "127.0.0.1:80")
		require.Error(t, err)
		assert.Contains(t, err.Error(), ErrWrongConnType)
	})

	t.Run("invalid target and port", func(t *testing.T) {
		u, _ := url.Parse("socks4://127.0.0.1:1080")
		s := &socks4{url: u, dialer: proxy.Direct}
		_, err := s.Dial("tcp", "no-port")
		require.Error(t, err)
		assert.Contains(t, err.Error(), ErrWrongURL)

		_, err = s.Dial("tcp", "127.0.0.1:99999")
		require.Error(t, err)
		assert.Contains(t, err.Error(), ErrWrongURL)
	})
}
