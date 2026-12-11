package main

import (
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var logE = log.New(os.Stderr, "[ERR] ", log.Ltime)
var logI = log.New(os.Stderr, "[INFO] ", log.Ltime)

func main() {
	c := http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
		},
		Timeout: time.Second * 5,
	}

	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		successed uint32
		failed    uint32
		ipMap     = make(map[string]bool, 100)

		start = time.Now()
	)

	for i := 0; i < 1e2; i++ {
		wg.Add(1)
		go func() {
			var (
				resp *http.Response
				bs   []byte
				err  error
			)
			defer func() {
				wg.Done()
				if err != nil || len(bs) == 0 {
					atomic.AddUint32(&failed, 1)
					if err == nil {
						logE.Printf("bad length of bytes: %d\n", len(bs))
					} else {
						logE.Println(err)
						logE.Printf("%s", bs)
					}
					return
				}
				remoteIP := strings.TrimSpace(string(bs))
				logI.Printf("IP: %s", remoteIP)
				mu.Lock()
				ipMap[remoteIP] = true
				mu.Unlock()
				atomic.AddUint32(&successed, 1)
			}()

			resp, err = c.Get("http://ip.kfd.me")
			if err != nil {
				return
			}
			defer resp.Body.Close()
			bs, err = io.ReadAll(resp.Body)
		}()
	}

	wg.Wait()
	logI.Printf("UniqIP: %d, OK: %d, Bad: %d, Use: %s",
		len(ipMap), successed, failed, use(start))
}

func use(s time.Time) time.Duration {
	return time.Since(s).Truncate(time.Millisecond)
}
