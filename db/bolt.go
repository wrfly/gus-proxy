package db

import (
	"fmt"
	"math/rand"
	"net"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	bolt "go.etcd.io/bbolt"

	"github.com/wrfly/gus-proxy/utils"
)

var bktName = []byte("DNS")

// LookupFunc resolves a domain name to IPv4 addresses.
type LookupFunc func(domain string) ([]string, error)

// DNS caches domain-to-IPv4 mappings in BoltDB.
type DNS struct {
	db     *bolt.DB
	lookup LookupFunc
}

// New opens (or creates) the BoltDB file at dbFileName and initializes the DNS bucket.
func New(dbFileName string) (*DNS, error) {
	dnsDB, err := bolt.Open(dbFileName, 0600, &bolt.Options{Timeout: 3 * time.Second})
	if err != nil {
		return nil, err
	}

	if err := dnsDB.Update(func(tx *bolt.Tx) error {
		_, err := tx.CreateBucketIfNotExists(bktName)
		if err != nil {
			return fmt.Errorf("create bucket: %w", err)
		}
		return nil
	}); err != nil {
		dnsDB.Close()
		return nil, err
	}

	return &DNS{
		db:     dnsDB,
		lookup: utils.LookupHost,
	}, nil
}

// SetLookupFunc overrides the DNS lookup function (primarily for testing).
func (d *DNS) SetLookupFunc(fn LookupFunc) {
	if fn != nil {
		d.lookup = fn
	}
}

// Close closes the underlying BoltDB.
func (d *DNS) Close() error {
	return d.db.Close()
}

// setDNS stores resolved IP addresses for domain.
func (d *DNS) setDNS(domain string, answer []string) error {
	answerStr := strings.Join(answer, "|")
	return d.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bktName)
		return b.Put([]byte(domain), []byte(answerStr))
	})
}

// query returns cached IP addresses for domain, or nil if not found.
func (d *DNS) query(domain string) (answer []string) {
	_ = d.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bktName)
		v := b.Get([]byte(domain))
		if len(v) == 0 {
			return nil
		}
		answer = strings.Split(string(v), "|")
		return nil
	})
	return answer
}

// SelectIP resolves domainPort (e.g. "ip.kfd.me:8080" or "ip.kfd.me") to a randomly
// selected IPv4 address and returns both the host IP and "ip:port".
func (d *DNS) SelectIP(domainPort string) (host, hostPort string) {
	domain, port, err := net.SplitHostPort(domainPort)
	if err != nil {
		domain = domainPort
		port = "80"
	}

	ips := d.query(domain)
	logrus.Debugf("query %s IP: %v", domain, ips)
	if len(ips) == 0 {
		digIPs, err := d.lookup(domain)
		if err != nil || len(digIPs) == 0 {
			logrus.Errorf("Dig Error: %v", err)
			return "127.0.0.1", net.JoinHostPort("127.0.0.1", port)
		}
		logrus.Debugf("Set DNS DB: domain: %s IP: %v", domain, digIPs)
		if err := d.setDNS(domain, digIPs); err != nil {
			logrus.Error(err)
		}
		ips = digIPs
	}

	host = ips[rand.Intn(len(ips))]
	hostPort = net.JoinHostPort(host, port)
	return host, hostPort
}
