package utils

import (
	"fmt"
	"net"
)

// LookupHost resolves IPv4 addresses for a domain or returns the literal IPv4 address.
func LookupHost(domain string) ([]string, error) {
	if ip := net.ParseIP(domain); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			return []string{ip4.String()}, nil
		}
		return nil, fmt.Errorf("no IPv4 address for %s", domain)
	}

	ips, err := net.LookupIP(domain)
	if err != nil {
		return nil, err
	}

	ipv4 := make([]string, 0, len(ips))
	for _, ip := range ips {
		if ip4 := ip.To4(); ip4 != nil {
			ipv4 = append(ipv4, ip4.String())
		}
	}
	if len(ipv4) == 0 {
		return nil, fmt.Errorf("no IPv4 address found for %s", domain)
	}

	return ipv4, nil
}
