package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/wrfly/gus-proxy/config"
	"github.com/wrfly/gus-proxy/db"
	"github.com/wrfly/gus-proxy/gus"
)

func runGus(conf *config.Config) error {
	if conf.Debug {
		logrus.SetLevel(logrus.DebugLevel)
	}
	logrus.Info("starting gus-proxy")

	if err := conf.Validate(); err != nil {
		return fmt.Errorf("bad config error: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup

	// Update proxy status periodically.
	readyChan := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		logrus.Info("updating proxies")
		conf.UpdateProxies()
		close(readyChan)

		interval := conf.ProxyUpdateInterval
		if interval <= 0 {
			interval = 30
		}
		tk := time.NewTicker(time.Second * time.Duration(interval))
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				conf.UpdateProxies()
			}
		}
	}()
	<-readyChan

	// Handle shutdown signals.
	logrus.Debug("handle sigs")
	sigStop := make(chan os.Signal, 2)
	signal.Notify(sigStop, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigStop)

	// Init DNS cache DB only when local DNS resolution is enabled.
	var dnsDB *db.DNS
	if conf.LocalDNS {
		logrus.Debug("init dns db")
		var err error
		dnsDB, err = db.New(conf.DBFilePath)
		if err != nil {
			return fmt.Errorf("init dns db: %w", err)
		}
		defer dnsDB.Close()
	}

	handler, err := gus.New(conf, dnsDB)
	if err != nil {
		return err
	}

	if conf.Debug {
		go func() {
			addr := fmt.Sprintf(":%s", conf.DebugPort)
			logrus.Infof("debug is serving on %s", addr)
			if err := http.ListenAndServe(addr, nil); err != nil {
				logrus.Error(err)
			}
		}()
	}

	srv := http.Server{
		Addr:    conf.ResolvedListenAddr(),
		Handler: handler,
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		logrus.Infof("serving on %s", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logrus.Error(err)
		}
	}()

	<-sigStop
	logrus.Info("about to stop")
	cancel()
	srvCtx, srvCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer srvCancel()
	if err := srv.Shutdown(srvCtx); err != nil {
		logrus.Errorf("server shutdown error: %v", err)
	}

	quit := make(chan struct{})
	go func() {
		wg.Wait()
		close(quit)
	}()

	select {
	case <-sigStop:
		srvCancel()
		_ = srv.Close()
		logrus.Warn("force quit!")
	case <-quit:
		logrus.Info("quit")
	}

	logrus.Info("gus-proxy stopped")
	return nil
}
