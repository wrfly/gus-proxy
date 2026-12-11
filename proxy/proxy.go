package proxy

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/elazarl/goproxy"
	"github.com/sirupsen/logrus"
	"golang.org/x/net/proxy"

	// socks4 proxy dialer
	_ "github.com/wrfly/gus-proxy/pkg/go-socks4"
	// shadowsocks proxy dialer
	_ "github.com/wrfly/gus-proxy/pkg/ss"
)

const (
	// AuthHeader is the HTTP header used for upstream proxy authentication.
	AuthHeader = "Proxy-Authorization"
)

func setBasicAuth(username, password string, req *http.Request) {
	req.Header.Set(AuthHeader, fmt.Sprintf("Basic %s", basicAuth(username, password)))
}

func basicAuth(username, password string) string {
	return base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
}

func proxyHTTP(httpAddr string) (*goproxy.ProxyHttpServer, error) {
	proxyURL, err := url.Parse(httpAddr)
	if err != nil {
		return nil, err
	}
	logrus.Debugf("new HTTP proxy Host: %s, Port: %s", proxyURL.Host, proxyURL.Port())

	proxyServer := goproxy.NewProxyHttpServer()
	proxyServer.Tr.Proxy = http.ProxyURL(proxyURL)
	proxyServer.OnRequest().HandleConnect(goproxy.AlwaysMitm)

	if proxyURL.User != nil && proxyURL.User.String() != "" {
		pass, _ := proxyURL.User.Password()
		user := proxyURL.User.Username()
		proxyServer.ConnectDial = proxyServer.
			NewConnectDialToProxyWithHandler(
				proxyURL.String(),
				func(req *http.Request) {
					setBasicAuth(user, pass, req)
				},
			)
		proxyServer.OnRequest().DoFunc(func(req *http.Request,
			ctx *goproxy.ProxyCtx) (*http.Request, *http.Response) {
			setBasicAuth(user, pass, req)
			return req, nil
		})
	} else {
		proxyServer.ConnectDial = proxyServer.NewConnectDialToProxy(proxyURL.String())
	}

	return proxyServer, nil
}

func proxyFromURL(u *url.URL) (*goproxy.ProxyHttpServer, error) {
	dialer, err := proxy.FromURL(u, proxy.Direct)
	if err != nil {
		return nil, err
	}

	prox := goproxy.NewProxyHttpServer()
	prox.Tr.Dial = dialer.Dial

	return prox, nil
}

func proxySocks5(socks5Addr string, auth proxy.Auth) (*goproxy.ProxyHttpServer, error) {
	var authPtr *proxy.Auth
	if auth.User != "" || auth.Password != "" {
		a := auth
		authPtr = &a
	}

	dialer, err := proxy.SOCKS5("tcp", socks5Addr, authPtr, proxy.Direct)
	if err != nil {
		return nil, err
	}

	prox := goproxy.NewProxyHttpServer()
	prox.Tr.Dial = dialer.Dial

	return prox, nil
}

func proxyDirect() *goproxy.ProxyHttpServer {
	return goproxy.NewProxyHttpServer()
}

func initGoProxy(host *Host) error {
	u, auth, scheme, hostAndPort, err := splitURL(host.Addr)
	if err != nil {
		return err
	}
	host.Auth = auth
	host.Type = scheme

	switch host.Type {
	case DIRECT:
		host.proxy = proxyDirect()
	case HTTP, HTTPS:
		host.proxy, err = proxyHTTP(host.Addr)
	case SOCKS5:
		host.proxy, err = proxySocks5(hostAndPort, host.Auth)
	case Shadowsocks, SOCKS4:
		host.proxy, err = proxyFromURL(u)
	default:
		return fmt.Errorf("[%s]: unknown protocol %s", host.Addr, host.Type)
	}

	return err
}

func splitURL(rawURL string) (u *url.URL, auth proxy.Auth, scheme, host string, err error) {
	u, err = url.Parse(rawURL)
	if err != nil {
		return nil, auth, "", "", err
	}
	scheme = strings.ToLower(u.Scheme)
	host = u.Host
	if u.User != nil {
		auth.User = u.User.Username()
		auth.Password, _ = u.User.Password()
	}

	return u, auth, scheme, host, nil
}
