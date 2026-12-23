// phonewifi joins a phone's hotspot while the Pi keeps its own hotspot running for the car.
//
//	phonewifi run      stay running (started by init)
//	phonewifi status   print what it is doing
//	phonewifi set      read the network name and password from two lines of input
//	phonewifi off      stop using the phone and go back to the normal Wi-Fi setup
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	defaultDir = "/data/vendor/tesla-android/phonewifi"
	listen     = "127.0.0.1:8082" // only lighttpd may reach it; it refuses other web sites
	apiPath    = "/api/phone-wifi"
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	cmd := ""
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "run":
		err = run(defaultDir)
	case "status":
		err = client(nil)
	case "set":
		in := bufio.NewReader(os.Stdin)
		name, _ := in.ReadString('\n')
		password, _ := in.ReadString('\n')
		err = client(&request{Enabled: true, Name: strings.TrimRight(name, "\r\n"), Password: strings.TrimRight(password, "\r\n")})
	case "off":
		err = client(&request{})
	default:
		err = fmt.Errorf("usage: %s run|status|set|off", filepath.Base(os.Args[0]))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	logPath := filepath.Join(dir, "phonewifi.log")
	if fi, err := os.Stat(logPath); err == nil && fi.Size() > 256<<10 {
		os.Rename(logPath, logPath+".old")
	}
	if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		log.SetOutput(f)
	}
	m, err := newMachine(dir, &pi{dir: dir})
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: listen, Handler: m.handler(), ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second}
	go func() { log.Fatal(srv.ListenAndServe()) }()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	m.loop(stop)
	return nil
}

func client(req *request) error {
	c := http.Client{Timeout: 10 * time.Second}
	var resp *http.Response
	var err error
	if req == nil {
		resp, err = c.Get("http://" + listen + apiPath)
	} else {
		b, _ := json.Marshal(req)
		resp, err = c.Post("http://"+listen+apiPath, "application/json", bytes.NewReader(b))
	}
	if err != nil {
		return fmt.Errorf("the phone Wi-Fi service does not answer: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s", strings.TrimSpace(string(body)))
	}
	var s status
	if err := json.Unmarshal(body, &s); err != nil {
		return err
	}
	fmt.Printf("%s: %s\n", s.State, s.Message)
	return nil
}
