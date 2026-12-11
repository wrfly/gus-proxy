package ss

import (
	"crypto/md5"
	"crypto/rand"
	"io"
	"net"
	"net/url"
	"testing"

	"github.com/shadowsocks/go-shadowsocks2/shadowaead"
	"github.com/shadowsocks/go-shadowsocks2/socks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/proxy"
)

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

// startMockSSServer runs an in-process AEAD_CHACHA20_POLY1305 echo server using
// shadowaead.NewReader/NewWriter directly to avoid go-shadowsocks2's process-global
// replay bloom filter rejecting salts written by the client in the same process.
func startMockSSServer(t *testing.T, password string) (string, <-chan string, func()) {
	t.Helper()
	ciph, err := shadowaead.Chacha20Poly1305(ssKDF(password, 32))
	require.NoError(t, err)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	targetCh := make(chan string, 4)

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
				targetCh <- tgt.String()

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
				_, _ = io.Copy(sw, sr)
			}(conn)
		}
	}()

	return ln.Addr().String(), targetCh, func() { _ = ln.Close() }
}

func TestShadowsocksDial(t *testing.T) {
	const (
		cipherName = "AEAD_CHACHA20_POLY1305"
		password   = "test-passw0rd"
	)

	addr, targetCh, closeSrv := startMockSSServer(t, password)
	defer closeSrv()

	u, err := url.Parse("ss://" + cipherName + ":" + password + "@" + addr)
	require.NoError(t, err)

	d, err := proxy.FromURL(u, proxy.Direct)
	require.NoError(t, err)

	c, err := d.Dial("tcp", "ip.kfd.me:80")
	require.NoError(t, err)
	defer c.Close()

	msg := []byte("ping shadowsocks")
	_, err = c.Write(msg)
	require.NoError(t, err)

	reply := make([]byte, len(msg))
	_, err = io.ReadFull(c, reply)
	require.NoError(t, err)
	assert.Equal(t, msg, reply)
	assert.Equal(t, "ip.kfd.me:80", <-targetCh)
}

func TestShadowsocksDialErrors(t *testing.T) {
	t.Run("missing user info", func(t *testing.T) {
		u, _ := url.Parse("ss://127.0.0.1:8388")
		_, err := proxy.FromURL(u, proxy.Direct)
		assert.Error(t, err)
	})

	t.Run("unknown cipher", func(t *testing.T) {
		u, _ := url.Parse("ss://UNKNOWN_CIPHER:pass@127.0.0.1:8388")
		_, err := proxy.FromURL(u, proxy.Direct)
		assert.Error(t, err)
	})

	t.Run("invalid target address", func(t *testing.T) {
		u, _ := url.Parse("ss://AEAD_CHACHA20_POLY1305:pass@127.0.0.1:1")
		d, err := proxy.FromURL(u, proxy.Direct)
		require.NoError(t, err)
		_, err = d.Dial("tcp", "invalid-target-without-port")
		assert.Error(t, err)
	})
}
