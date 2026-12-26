package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	apIface = "wlan0"
	// Android manages every eth<digit> link as a wired network: address, DNS, routes and sharing
	// it with the hotspot. With this name the phone link needs no change to Android.
	phoneIface = "eth9"
	driver     = "brcmfmac"
	// The Pi's Wi-Fi chip normally does the password exchange itself and gets stuck on iPhones.
	// These two bits (FWSUP, FWAUTH) leave it to wpa_supplicant and hostapd.
	driverOption = "feature_disable=0x82000"
	wpaDir       = "/data/vendor/wifi/wpa"
	wpaSockets   = wpaDir + "/sockets"
	wpaConf      = wpaDir + "/phonewifi.conf"
	aidWifi      = 1010 // Android's "wifi" user
	propPrefix   = "persist.tesla-android.softap."
)

var softapProps = []string{"band_type", "channel", "channel_width"}

type pi struct {
	dir string
	wpa *exec.Cmd
	mod string
	// The Wi-Fi chip's SDIO controller: its driver's folder in /sys, and its name there.
	ctlDriver, ctlName string
}

func command(limit time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		err = fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, msg)
	}
	return string(out), err
}

func do(name string, args ...string) error {
	_, err := command(20*time.Second, name, args...)
	return err
}

func exists(iface string) bool {
	_, err := os.Stat("/sys/class/net/" + iface)
	return err == nil
}

func waitFor(limit time.Duration, ok func() bool) bool {
	for end := time.Now().Add(limit); ; time.Sleep(300 * time.Millisecond) {
		if ok() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// parseHotspot finds the frequency of the access point in "iw dev".
func parseHotspot(out string) int {
	ap := false
	for line := range strings.Lines(out) {
		f := strings.Fields(line)
		switch {
		case len(f) == 0:
		case f[0] == "Interface":
			ap = false
		case f[0] == "type":
			ap = len(f) > 1 && f[1] == "AP"
		case f[0] == "channel" && ap && len(f) > 2:
			n, _ := strconv.Atoi(strings.TrimPrefix(f[2], "("))
			return n
		}
	}
	return 0
}

// HotspotFreq is 0 unless the hotspot is really running. After a failed start, iw still lists the
// interface as an access point on its old channel, but the link is down.
func (p *pi) HotspotFreq() int {
	if b, err := os.ReadFile("/sys/class/net/" + apIface + "/operstate"); err != nil || strings.TrimSpace(string(b)) != "up" {
		return 0
	}
	out, _ := command(5*time.Second, "iw", "dev")
	return parseHotspot(out)
}

func (p *pi) Ready() bool    { return p.HotspotFreq() != 0 }
func (p *pi) Leftover() bool { return exists(phoneIface) || p.savedExists() }

func (p *pi) savedPath() string { return filepath.Join(p.dir, "softap.saved") }
func (p *pi) savedExists() bool { _, err := os.Stat(p.savedPath()); return err == nil }

// restoreProps puts the owner's hotspot settings back. They are only replaced while the hotspot
// starts, because that is when Android reads them.
func (p *pi) restoreProps() error {
	b, err := os.ReadFile(p.savedPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for i, v := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if i < len(softapProps) {
			err = errors.Join(err, do("setprop", propPrefix+softapProps[i], v))
		}
	}
	if err != nil {
		return err
	}
	return os.Remove(p.savedPath())
}

func (p *pi) borrowProps(values ...int) error {
	if !p.savedExists() {
		var old []string
		for _, k := range softapProps {
			v, err := command(5*time.Second, "getprop", propPrefix+k)
			if err != nil {
				return err
			}
			old = append(old, strings.TrimSpace(v))
		}
		tmp := p.savedPath() + ".tmp"
		if err := os.WriteFile(tmp, []byte(strings.Join(old, "\n")+"\n"), 0o600); err != nil {
			return err
		}
		if err := os.Rename(tmp, p.savedPath()); err != nil {
			return err
		}
	}
	for i, k := range softapProps {
		if err := do("setprop", propPrefix+k, strconv.Itoa(values[i])); err != nil {
			return err
		}
	}
	return nil
}

func (p *pi) stopHotspot() {
	do("cmd", "wifi", "stop-softap")
	waitFor(8*time.Second, func() bool { return p.HotspotFreq() == 0 })
	// Android is still tearing the hotspot down after the channel is gone. The driver must not be
	// unloaded under it.
	time.Sleep(3 * time.Second)
}

func (p *pi) Hotspot(freq int) (err error) {
	p.stopHotspot()
	if freq != 0 {
		band, ch, width, ok := channel(freq)
		if !ok {
			return fmt.Errorf("%d MHz cannot be shared", freq)
		}
		defer func() { err = errors.Join(err, p.restoreProps()) }()
		if err := p.borrowProps(band, ch, width); err != nil {
			return err
		}
	}
	// The same region setting Tesla Android uses.
	do("iw", "reg", "set", "PH")
	time.Sleep(time.Second)
	_, err = command(30*time.Second, "cmd", "wifi", "start-softap-with-existing-config")
	got := 0
	if !waitFor(12*time.Second, func() bool { got = p.HotspotFreq(); return got != 0 }) {
		return errors.Join(err, errors.New("the hotspot did not start"))
	}
	if freq != 0 && got != freq {
		return fmt.Errorf("the hotspot started on %d MHz instead of %d", got, freq)
	}
	do("iw", "dev", apIface, "set", "power_save", "off")
	return nil
}

func (p *pi) module() (string, error) {
	if p.mod == "" {
		// This is a link on some images, and WalkDir does not follow one.
		root, err := filepath.EvalSymlinks("/vendor/lib/modules")
		if err != nil {
			return "", err
		}
		filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.Name() == driver+".ko" {
				p.mod = path
				return fs.SkipAll
			}
			return nil
		})
	}
	if p.mod == "" {
		return "", errors.New("the Wi-Fi driver file was not found")
	}
	return p.mod, nil
}

// sdioController picks the controller out of the resolved path of an SDIO device, such as
// /sys/devices/platform/soc/fe300000.mmcnr/mmc_host/mmc1/mmc1:0001/mmc1:0001:1
func sdioController(path string) (string, bool) {
	ctl, _, ok := strings.Cut(path, "/mmc_host/")
	return ctl, ok && strings.HasPrefix(ctl, "/sys/devices/platform/")
}

func (p *pi) findController() {
	devices, _ := filepath.Glob("/sys/bus/sdio/devices/*")
	for _, d := range devices {
		path, err := filepath.EvalSymlinks(d)
		if err != nil {
			continue
		}
		ctl, ok := sdioController(path)
		if !ok {
			continue
		}
		// Never reset a controller that also has storage on it.
		if disks, err := filepath.Glob(ctl + "/mmc_host/*/*/block"); err != nil || len(disks) > 0 {
			continue
		}
		if drv, err := filepath.EvalSymlinks(ctl + "/driver"); err == nil {
			p.ctlDriver, p.ctlName = drv, filepath.Base(ctl)
			return
		}
	}
}

// resetChip restarts the Wi-Fi chip. Reloading only the driver works a few times, and then the
// chip stops answering until it is reset or the Pi restarts.
func (p *pi) resetChip() error {
	p.findController()
	if p.ctlName == "" {
		log.Print("no separate Wi-Fi controller found, reloading without a reset")
		return nil
	}
	if err := os.WriteFile(p.ctlDriver+"/unbind", []byte(p.ctlName), 0); err != nil {
		log.Printf("controller unbind: %v", err) // it may already be unbound
	}
	time.Sleep(500 * time.Millisecond)
	if err := os.WriteFile(p.ctlDriver+"/bind", []byte(p.ctlName), 0); err != nil {
		return fmt.Errorf("controller bind: %w", err)
	}
	if !waitFor(10*time.Second, func() bool { d, _ := filepath.Glob("/sys/bus/sdio/devices/*"); return len(d) > 0 }) {
		return errors.New("the Wi-Fi chip did not come back after a reset")
	}
	return nil
}

func (p *pi) reload(options ...string) error {
	mod, err := p.module()
	if err != nil {
		return err
	}
	if _, err := os.Stat("/sys/module/" + driver); err == nil {
		if err := do("rmmod", driver); err != nil {
			return err
		}
	}
	if err := p.resetChip(); err != nil {
		return err
	}
	if err := do("insmod", append([]string{mod}, options...)...); err != nil {
		return err
	}
	if !waitFor(20*time.Second, func() bool { return exists(apIface) }) {
		return errors.New("Wi-Fi did not come back after reloading the driver")
	}
	time.Sleep(time.Second)
	return nil
}

// secondAddress gives the hotspot its own hardware address, derived from the chip's.
func secondAddress(mac string) (string, error) {
	a, err := net.ParseMAC(strings.TrimSpace(mac))
	if err != nil || len(a) != 6 {
		return "", fmt.Errorf("bad hardware address %q", mac)
	}
	if a[0]&2 == 0 {
		a[0] |= 2
	} else {
		a[0] ^= 4
	}
	return a.String(), nil
}

func (p *pi) Enter() error {
	if _, err := p.module(); err != nil {
		return err // before touching the hotspot
	}
	p.stopHotspot()
	if err := p.reload(driverOption); err != nil {
		return err
	}
	b, err := os.ReadFile("/sys/class/net/" + apIface + "/address")
	if err != nil {
		return err
	}
	mac, err := secondAddress(string(b))
	if err != nil {
		return err
	}
	for _, c := range [][]string{
		{"ip", "link", "set", apIface, "down"},
		{"ip", "link", "set", apIface, "name", phoneIface},
		{"ip", "link", "set", phoneIface, "up"},
		{"iw", "dev", phoneIface, "set", "power_save", "off"},
		{"iw", "dev", phoneIface, "interface", "add", apIface, "type", "__ap"},
		{"ip", "link", "set", apIface, "address", mac},
	} {
		if err := do(c[0], c[1:]...); err != nil {
			return err
		}
	}
	return nil
}

func (p *pi) Leave() error {
	p.Drop()
	p.stopHotspot()
	err := p.restoreProps()
	// Whatever went wrong, try to give the car its hotspot back.
	err = errors.Join(err, p.reload(), p.Hotspot(0))
	p.WakeCable()
	return err
}

func (p *pi) Scan(freqs ...int) ([]network, error) {
	args := []string{"dev", phoneIface, "scan"}
	if len(freqs) > 0 {
		args = append(args, "freq")
		for _, f := range freqs {
			args = append(args, strconv.Itoa(f))
		}
	}
	out, err := command(20*time.Second, "iw", args...)
	if err != nil {
		return nil, err
	}
	return parseScan(out), nil
}

func supplicantConfig(c credential, freq int) string {
	return fmt.Sprintf("ctrl_interface=%s\nap_scan=1\np2p_disabled=1\nnetwork={\n ssid=%s\n psk=%s\n scan_ssid=1\n scan_freq=%d\n key_mgmt=WPA-PSK\n ieee80211w=0\n disabled=1\n}\n",
		wpaSockets, c.SSID, c.PSK, freq)
}

func (p *pi) Join(c credential, freq int) error {
	if p.wpa != nil {
		if _, err := ask("SELECT_NETWORK 0"); err == nil {
			return nil
		}
		p.Drop()
	}
	if err := os.WriteFile(wpaConf, []byte(supplicantConfig(c, freq)), 0o600); err != nil {
		return err
	}
	// wpa_supplicant gives up root for this user before it reads the file.
	if err := os.Chown(wpaConf, aidWifi, aidWifi); err != nil {
		return err
	}
	cmd := exec.Command("/vendor/bin/hw/wpa_supplicant", "-i"+phoneIface, "-Dnl80211", "-c"+wpaConf, "-O"+wpaSockets)
	if err := cmd.Start(); err != nil {
		return err
	}
	p.wpa = cmd
	if !waitFor(8*time.Second, func() bool { r, err := ask("PING"); return err == nil && r == "PONG" }) {
		p.Drop()
		return errors.New("wpa_supplicant did not start")
	}
	_, err := ask("SELECT_NETWORK 0")
	return err
}

func (p *pi) Joined() (ok, keyRefused bool) {
	s, err := ask("STATUS")
	if err != nil {
		return false, false
	}
	return strings.Contains("\n"+s, "\nwpa_state=COMPLETED"), strings.Contains("\n"+s, "\nwpa_state=4WAY_HANDSHAKE")
}

func (p *pi) Drop() {
	if p.wpa != nil {
		p.wpa.Process.Kill()
		p.wpa.Wait()
		p.wpa = nil
	}
	os.Remove(filepath.Join(wpaSockets, phoneIface))
	os.Remove(wpaConf)
}

func (p *pi) Internet() (phone, cable bool) {
	all, err := net.Interfaces()
	if err != nil {
		log.Printf("interfaces: %v", err)
	}
	for _, i := range all {
		if !strings.HasPrefix(i.Name, "eth") || !hasIPv4(&i) {
			continue
		}
		if i.Name == phoneIface {
			phone = true
		} else {
			cable = true
		}
	}
	return phone, cable
}

func (p *pi) Bounce() {
	do("ip", "link", "set", phoneIface, "down")
	time.Sleep(time.Second)
	do("ip", "link", "set", phoneIface, "up")
	ask("REASSOCIATE")
}

// WakeCable restarts wired links that are plugged in but have no address. Android gives up on them
// while the phone's link works, and does not try again when it goes.
func (p *pi) WakeCable() {
	links, _ := filepath.Glob("/sys/class/net/eth*")
	for _, l := range links {
		name := filepath.Base(l)
		if b, err := os.ReadFile(l + "/carrier"); name == phoneIface || err != nil || strings.TrimSpace(string(b)) != "1" {
			continue
		}
		if i, err := net.InterfaceByName(name); err != nil || hasIPv4(i) {
			continue
		}
		log.Printf("%s has no address, restarting it", name)
		do("ip", "link", "set", name, "down")
		time.Sleep(time.Second)
		do("ip", "link", "set", name, "up")
	}
}

func hasIPv4(i *net.Interface) bool {
	addrs, _ := i.Addrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLinkLocalUnicast() {
			return true
		}
	}
	return false
}

// ask sends one command to wpa_supplicant's control socket.
func ask(cmd string) (string, error) {
	local := filepath.Join(wpaSockets, "phonewifi-ctl")
	os.Remove(local)
	c, err := net.DialUnix("unixgram", &net.UnixAddr{Name: local, Net: "unixgram"},
		&net.UnixAddr{Name: filepath.Join(wpaSockets, phoneIface), Net: "unixgram"})
	if err != nil {
		return "", err
	}
	defer os.Remove(local)
	defer c.Close()
	os.Chown(local, aidWifi, aidWifi)
	c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write([]byte(cmd)); err != nil {
		return "", err
	}
	b := make([]byte, 8192)
	n, err := c.Read(b)
	if err != nil {
		return "", err
	}
	r := strings.TrimSpace(string(b[:n]))
	if strings.HasPrefix(r, "FAIL") {
		return "", fmt.Errorf("wpa_supplicant refused %s", strings.Fields(cmd)[0])
	}
	return r, nil
}
