package ss

import (
	"fmt"
	"net"
	"net/url"

	"github.com/shadowsocks/go-shadowsocks2/core"
	"github.com/shadowsocks/go-shadowsocks2/socks"
	"github.com/sirupsen/logrus"
	"golang.org/x/net/proxy"
)

func init() {
	proxy.RegisterDialerType("ss", ssDialer)
}

func ssDialer(u *url.URL, d proxy.Dialer) (proxy.Dialer, error) {
	if u.User == nil {
		return nil, fmt.Errorf("empty user")
	}

	cipherName := u.User.Username()
	passwd, _ := u.User.Password()

	logrus.Debugf("init url: %+v %s", u, cipherName)
	cipher, err := core.PickCipher(cipherName, []byte{}, passwd)
	if err != nil {
		return nil, fmt.Errorf("pick cipher err: %w", err)
	}

	return &shadowsocks{
		dialer: d,
		cipher: cipher,
		server: u.Host,
	}, nil
}

type shadowsocks struct {
	dialer proxy.Dialer

	cipher core.Cipher
	server string
}

func (ss *shadowsocks) Dial(network, addr string) (net.Conn, error) {
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		if ss.dialer != nil {
			return ss.dialer.Dial(network, addr)
		}
		return net.Dial(network, addr)
	}

	tgt := socks.ParseAddr(addr)
	if tgt == nil {
		return nil, fmt.Errorf("invalid target address: %s", addr)
	}

	var (
		rc  net.Conn
		err error
	)
	if ss.dialer != nil {
		rc, err = ss.dialer.Dial("tcp", ss.server)
	} else {
		rc, err = net.Dial("tcp", ss.server)
	}
	if err != nil {
		return nil, fmt.Errorf("dial target err: %w", err)
	}

	rc = ss.cipher.StreamConn(rc)
	if _, err := rc.Write(tgt); err != nil {
		rc.Close()
		return nil, fmt.Errorf("write target addr err: %w", err)
	}
	return rc, nil
}
