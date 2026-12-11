package proxy

// Supported scheduling methods.
const (
	RR     = "round_robin"
	RANDOM = "random"
	PING   = "ping"
)

// Supported proxy protocols.
const (
	DIRECT      = "direct"
	HTTP        = "http"
	HTTPS       = "https"
	SOCKS4      = "socks4"
	SOCKS5      = "socks5"
	Shadowsocks = "ss"
)
