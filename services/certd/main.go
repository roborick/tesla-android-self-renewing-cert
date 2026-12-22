// certd keeps the Tesla Android web server's certificate valid on the device.
//
//	certd prepare   run before lighttpd: guarantee a loadable certificate and config
//	certd run       stay running: renew when needed
//	certd once      renew now if needed, then exit
//	certd status    print the current certificate
//	certd register  get a free <name>.dashperch.com, unless a domain is already set
package main

import (
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

const (
	minBackoff = time.Minute
	maxBackoff = 6 * time.Hour
	checkEvery = 6 * time.Hour
	// Restarting the web server interrupts the display for a moment, so a
	// renewal waits for the next boot unless the old certificate is nearly out.
	urgent = 72 * time.Hour
)

// A clock earlier than this has not been set yet.
var clockFloor = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func needsRenewal(c *x509.Certificate, now time.Time) bool {
	if selfSigned(c) {
		return true
	}
	life := c.NotAfter.Sub(c.NotBefore)
	return now.After(c.NotAfter.Add(-life / 3))
}

func needsRestart(c *x509.Certificate, now time.Time) bool {
	return selfSigned(c) || now.Add(urgent).After(c.NotAfter)
}

type daemon struct {
	dir     string
	now     func() time.Time
	obtain  func(context.Context, string, *Config) error
	restart func() error
	setup   func(context.Context) error // optional: configure a new device
}

func (d *daemon) step(ctx context.Context) error {
	now := d.now()
	if now.Before(clockFloor) {
		return errors.New("clock is not set yet")
	}
	c, err := loadConfig(d.dir)
	if errors.Is(err, errNotConfigured) && d.setup != nil {
		if err = d.setup(ctx); err == nil {
			c, err = loadConfig(d.dir)
		}
	}
	if err != nil {
		return err
	}
	cur, err := loadPair(filepath.Join(d.dir, currentPEM), c.Domain)
	if err != nil {
		return fmt.Errorf("current certificate (reboot to apply a new domain): %w", err)
	}
	if !needsRenewal(cur, now) {
		return nil
	}
	// A renewal may already be waiting for the next boot.
	if next, err := loadPair(filepath.Join(d.dir, nextPEM), c.Domain); err != nil || needsRenewal(next, now) {
		log.Printf("requesting a certificate for %s", c.Domain)
		ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
		defer cancel()
		if err := d.obtain(ctx, d.dir, c); err != nil {
			return err
		}
		log.Print("new certificate stored")
	}
	if !needsRestart(cur, now) {
		return nil
	}
	if ok, err := promote(d.dir, c.Domain); err != nil || !ok {
		return errors.Join(errors.New("new certificate was not usable"), err)
	}
	log.Print("switching the web server to the new certificate")
	return d.restart()
}

func (d *daemon) run(ctx context.Context) {
	backoff := minBackoff
	for {
		wait := checkEvery
		if err := d.step(ctx); err != nil {
			log.Print(err)
			wait = backoff
			backoff = min(backoff*2, maxBackoff)
		} else {
			backoff = minBackoff
		}
		time.Sleep(wait)
	}
}

const maxLog = 64 << 10

func openLog(path string) (*os.File, error) {
	mode := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if st, err := os.Stat(path); err == nil && st.Size() > maxLog {
		mode |= os.O_TRUNC
	}
	return os.OpenFile(path, mode, 0o600)
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("certd: ")
	dir := flag.String("dir", "/data/vendor/tesla-android/certd", "state directory")
	redirect := flag.String("redirect", "/vendor/tesla-android/lighttpd/www-redirect/index.html", "redirect page template")
	restart := flag.String("restart", "setprop ctl.restart lighttpd", "command that restarts the web server")
	freeName := flag.Bool("free-name", false, "with run: register a free name if no domain is set")
	nameAPI := flag.String("names", perchAPI, "free name service")
	flag.Parse()

	if cmd := flag.Arg(0); cmd == "prepare" || cmd == "run" {
		// Android discards what services print, so keep a small log of our own.
		if f, err := openLog(filepath.Join(*dir, "certd.log")); err == nil {
			defer f.Close()
			log.SetOutput(io.MultiWriter(os.Stderr, f))
			log.SetFlags(log.LstdFlags)
		}
	}
	d := &daemon{dir: *dir, now: time.Now, obtain: obtain, restart: func() error {
		// The web server's config depends on which certificate is in place.
		if err := prepare(*dir, *redirect); err != nil {
			return err
		}
		return exec.Command("sh", "-c", *restart).Run()
	}}
	if *freeName {
		d.setup = func(ctx context.Context) error {
			if _, err := register(ctx, *dir, *nameAPI); err != nil {
				return err
			}
			return d.restart()
		}
	}
	ctx := context.Background()
	var err error
	switch flag.Arg(0) {
	case "prepare":
		err = prepare(*dir, *redirect)
	case "run":
		d.run(ctx)
	case "once":
		err = d.step(ctx)
	case "register":
		var domain string
		if domain, err = register(ctx, *dir, *nameAPI); err == nil {
			fmt.Println(domain)
		}
	case "status":
		var c *Config
		if c, err = loadConfig(*dir); err == nil {
			var cert *x509.Certificate
			if cert, err = loadPair(filepath.Join(*dir, currentPEM), c.Domain); err == nil {
				fmt.Printf("%s: issued by %q, expires %s\n", c.Domain, cert.Issuer.String(), cert.NotAfter.Format(time.RFC3339))
			}
		}
	default:
		flag.Usage()
		os.Exit(2)
	}
	if err != nil {
		log.Fatal(err)
	}
}
