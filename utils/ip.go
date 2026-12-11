package utils

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// DefaultIPCheckURL is the default endpoint used to resolve the public IP address.
const DefaultIPCheckURL = "http://ip.kfd.me"

// DefaultIPCheckTimeout is the default timeout for public IP health checks.
const DefaultIPCheckTimeout = 8 * time.Second

// PublicIP returns the current host's public IP by querying DefaultIPCheckURL.
func PublicIP() (string, error) {
	return PublicIPFrom(DefaultIPCheckURL, nil)
}

// PublicIPFrom fetches the public IP address from checkURL using the provided
// HTTP client (or a default 8-second timeout client when client is nil).
func PublicIPFrom(checkURL string, client *http.Client) (string, error) {
	if client == nil {
		client = &http.Client{
			Timeout: DefaultIPCheckTimeout,
		}
	}
	resp, err := client.Get(checkURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected status code %d from %s", resp.StatusCode, checkURL)
	}

	bs, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(bs)), nil
}
