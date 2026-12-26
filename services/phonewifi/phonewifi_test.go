package main

import (
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fake struct {
	wakes            int
	t                *testing.T
	nets             []network
	ap, own          int
	entered, joined  bool
	refuse           bool // wrong password
	enterErr         error
	leaveFails       int // the next restores that leave the Pi without a hotspot
	noHotspotOn      int
	phone, cable     bool
	enters, leaves   int
	moves, bounces   int
	joins, fullScans int
}

func (f *fake) WakeCable()     { f.wakes++ }
func (f *fake) Ready() bool    { return true }
func (f *fake) Leftover() bool { return false }
func (f *fake) Enter() error {
	f.enters++
	f.ap = 0
	f.entered = f.enterErr == nil
	return f.enterErr
}
func (f *fake) Leave() error {
	f.leaves++
	f.entered, f.joined, f.ap = false, false, 0
	if f.leaveFails > 0 {
		f.leaveFails--
		return errors.New("no hotspot")
	}
	f.ap = f.own
	return nil
}
func (f *fake) Hotspot(freq int) error {
	f.moves++
	if freq == 0 {
		freq = f.own
	}
	if freq == f.noHotspotOn {
		f.ap = 0
		return errors.New("no")
	}
	f.ap = freq
	return nil
}
func (f *fake) HotspotFreq() int { return f.ap }
func (f *fake) Scan(freqs ...int) ([]network, error) {
	if !f.entered {
		f.t.Fatal("scan without the client interface")
	}
	if len(freqs) == 0 {
		f.fullScans++
	}
	return f.nets, nil
}
func (f *fake) Join(_ credential, freq int) error {
	if f.ap != freq {
		f.t.Fatalf("joining on %d while the hotspot is on %d", freq, f.ap)
	}
	f.joins++
	f.joined = !f.refuse
	return nil
}
func (f *fake) Joined() (bool, bool)   { return f.joined, f.refuse }
func (f *fake) Drop()                  { f.joined = false }
func (f *fake) Internet() (bool, bool) { return f.phone, f.cable }
func (f *fake) Bounce()                { f.bounces++; f.phone = true }

func setup(t *testing.T) (*machine, *fake, func(time.Duration)) {
	f := &fake{t: t, ap: 5220, own: 5220}
	m, err := newMachine(t.TempDir(), f)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Unix(1e9, 0)
	m.now = func() time.Time { return clock }
	m.sleep = func(d time.Duration) bool { clock = clock.Add(d); return true }
	return m, f, func(d time.Duration) {
		for end := clock.Add(d); clock.Before(end); {
			clock = clock.Add(max(m.step(), time.Second))
		}
	}
}

func on(t *testing.T, m *machine, name string) {
	t.Helper()
	if err := m.apply(request{Enabled: true, Name: name, Password: "secret-pass"}); err != nil {
		t.Fatal(err)
	}
	<-m.changed // as loop does
}

func phone(freq int) network { return network{"Anna’s iPhone", freq, -50, true} }

func TestJoinsMovesHotspotAndRemembersChannel(t *testing.T) {
	m, f, run := setup(t)
	f.nets, f.phone = []network{{"other", 2412, -40, true}, phone(5745)}, true
	on(t, m, "Anna's iPhone") // typed with a straight apostrophe
	run(time.Minute)
	if m.st.State != "connected" || f.ap != 5745 || m.cfg.Freq != 5745 {
		t.Fatalf("%+v ap=%d", m.st, f.ap)
	}
	// After a restart the hotspot starts there straight away: one start, no move.
	n, _ := newMachine(filepath.Dir(m.path), f)
	n.now, n.sleep = m.now, m.sleep
	f.moves = 0
	n.step()
	if f.moves != 1 || f.ap != 5745 {
		t.Fatalf("moves=%d ap=%d", f.moves, f.ap)
	}
}

func TestPhoneAbsentKeepsHotspotAndCalmsDown(t *testing.T) {
	m, f, run := setup(t)
	f.nets = []network{{"home", 5180, -40, true}, {"cafe", 2412, -40, false}}
	on(t, m, "Anna's iPhone")
	run(time.Hour)
	if m.st.State != "searching" || f.ap != 5220 || f.moves != 1 {
		t.Fatalf("%+v ap=%d moves=%d", m.st, f.ap, f.moves)
	}
	if f.fullScans > 25 {
		t.Fatalf("%d full scans in an hour disturb the car", f.fullScans)
	}
	if strings.Join(m.st.Seen, ",") != "home" {
		t.Fatalf("seen %v", m.st.Seen)
	}
}

func TestPhoneLeavesAndReturnsOnAnotherChannel(t *testing.T) {
	m, f, run := setup(t)
	f.nets, f.phone = []network{phone(5745)}, true
	on(t, m, "Anna’s iPhone")
	run(time.Minute)
	f.nets, f.joined = nil, false
	run(time.Minute)
	run(10 * time.Minute)
	if m.st.State != "searching" || f.ap == 0 || f.wakes != 3 {
		t.Fatalf("%+v wakes=%d", m.st, f.wakes)
	}
	f.nets = []network{phone(5180)}
	run(time.Minute)
	if m.st.State != "connected" || f.ap != 5180 {
		t.Fatalf("%+v ap=%d", m.st, f.ap)
	}
}

func TestWrongPassword(t *testing.T) {
	m, f, run := setup(t)
	f.nets, f.refuse = []network{phone(5745)}, true
	on(t, m, "Anna’s iPhone")
	run(10 * time.Minute)
	if m.st.State != "problem" || !strings.Contains(m.st.Message, "password") || f.ap != 5745 {
		t.Fatalf("%+v", m.st)
	}
	f.refuse, f.phone = false, true
	run(2 * time.Minute)
	if m.st.State != "connected" {
		t.Fatalf("does not recover: %+v", m.st)
	}
}

func TestChannelThatCannotBeShared(t *testing.T) {
	for _, tc := range []struct{ freq, broken int }{{5500, 0}, {5745, 5745}} {
		m, f, run := setup(t)
		f.nets, f.noHotspotOn = []network{phone(tc.freq)}, tc.broken
		on(t, m, "Anna’s iPhone")
		run(10 * time.Minute)
		if f.joins != 0 || f.ap != 5220 || !strings.Contains(m.st.Message, "cannot share") || f.moves > 3 {
			t.Fatalf("%+v joins=%d ap=%d moves=%d", m.st, f.joins, f.ap, f.moves)
		}
	}
}

func TestPhoneOn2GHzLeavesTheHotspotAlone(t *testing.T) {
	m, f, run := setup(t)
	strong := phone(2417)
	strong.signal = -20
	f.nets, f.phone = []network{strong}, true
	on(t, m, "Anna’s iPhone")
	run(10 * time.Minute)
	if f.joins != 0 || f.ap != 5220 || f.moves != 1 || !strings.Contains(m.st.Message, "2.4 GHz") {
		t.Fatalf("%+v ap=%d moves=%d", m.st, f.ap, f.moves)
	}
	// The same phone on 5 GHz as well is used there, although 2.4 GHz is stronger.
	f.nets = []network{strong, phone(5745)}
	run(6 * time.Minute)
	if m.st.State != "connected" || f.ap != 5745 {
		t.Fatalf("%+v ap=%d", m.st, f.ap)
	}
}

func TestCableWinsAndPhoneTakesOver(t *testing.T) {
	m, f, run := setup(t)
	f.nets, f.cable = []network{phone(5745)}, true
	on(t, m, "Anna’s iPhone")
	run(5 * time.Minute)
	if f.bounces != 0 || !strings.Contains(m.st.Message, "cable") {
		t.Fatalf("%+v bounces=%d", m.st, f.bounces)
	}
	f.cable = false
	run(time.Minute)
	if f.bounces != 1 || m.st.Message != "The Pi is using the phone's internet." {
		t.Fatalf("%+v bounces=%d", m.st, f.bounces)
	}
}

func TestUnsupportedPiGoesBackToNormal(t *testing.T) {
	m, f, run := setup(t)
	f.enterErr = errors.New("driver")
	on(t, m, "x")
	run(time.Hour)
	if m.st.State != "error" || f.enters != 3 || f.leaves != 3 || f.ap != 5220 {
		t.Fatalf("%+v %+v", m.st, f)
	}
}

func TestRestoreIsRetriedUntilTheHotspotIsBack(t *testing.T) {
	m, f, run := setup(t)
	f.enterErr, f.leaveFails = errors.New("driver"), 1000
	on(t, m, "x")
	run(10 * time.Minute)
	if f.enters != 1 || f.leaves < 5 || !strings.Contains(m.st.Message, "not back yet") {
		t.Fatalf("%+v %+v", m.st, f)
	}
	f.leaveFails = 0
	run(time.Hour)
	if f.ap != 5220 || f.enters != 3 || m.cfg.Enabled || !strings.Contains(m.st.Message, "switched off") {
		t.Fatalf("%+v %+v", m.st, f)
	}
	// It stays off after a restart, and can be switched on again without the password.
	n, _ := newMachine(filepath.Dir(m.path), f)
	n.now, n.sleep = m.now, m.sleep
	n.step()
	if f.enters != 3 || n.st.State != "off" {
		t.Fatalf("%+v %+v", n.st, f)
	}
	f.enterErr = nil
	if err := n.apply(request{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	n.reset()
	n.step()
	if !n.entered || n.cfg.Starts != 0 {
		t.Fatalf("%+v", n.cfg)
	}
}

func TestSwitchingOffRetriesTheRestore(t *testing.T) {
	m, f, run := setup(t)
	f.nets, f.phone = []network{phone(5745)}, true
	on(t, m, "Anna’s iPhone")
	run(time.Minute)
	f.leaveFails = 2
	m.apply(request{})
	m.reset()
	run(5 * time.Minute)
	if m.st.State != "off" || f.leaves != 3 || f.ap != 5220 {
		t.Fatalf("%+v %+v", m.st, f)
	}
}

// Someone who loses the Pi's Wi-Fi pulls the plug, possibly before the third failure.
func TestFailuresCountAcrossRestarts(t *testing.T) {
	m, f, _ := setup(t)
	f.enterErr, f.leaveFails = errors.New("driver"), 1000
	on(t, m, "x")
	for range 6 {
		n, _ := newMachine(filepath.Dir(m.path), f)
		n.now, n.sleep = m.now, m.sleep
		f.ap = f.own // a restart brings the normal hotspot back
		n.step()
		n.step()
	}
	if f.enters != 3 || f.ap != 5220 {
		t.Fatalf("still taking the hotspot away: %+v", f)
	}
}

func TestOffRestoresAndKeepsKey(t *testing.T) {
	m, f, run := setup(t)
	f.nets, f.phone = []network{phone(5745)}, true
	on(t, m, "Anna’s iPhone")
	run(time.Minute)
	m.apply(request{})
	m.reset()
	run(time.Minute)
	if m.st.State != "off" || f.leaves != 1 || f.ap != 5220 {
		t.Fatalf("%+v", m.st)
	}
	if err := m.apply(request{Enabled: true}); err != nil {
		t.Fatal("cannot switch on again without the password:", err)
	}
	if err := m.apply(request{Enabled: true, Name: "someone else"}); err == nil {
		t.Fatal("a new name was accepted without a password")
	}
}

func TestAPI(t *testing.T) {
	m, _, _ := setup(t)
	call := func(method, kind, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, apiPath, strings.NewReader(body))
		r.Header.Set("Content-Type", kind)
		w := httptest.NewRecorder()
		m.handler().ServeHTTP(w, r)
		return w
	}
	good := `{"enabled":true,"name":"n\"}\npsk=x","password":"secret-pass"}`
	if w := call("POST", "text/plain", good); w.Code != 415 {
		t.Fatal(w.Code)
	}
	if w := call("POST", "application/json", `{"enabled":true,"name":"n","password":"short"}`); w.Code != 400 {
		t.Fatal(w.Code)
	}
	w := call("POST", "application/json; charset=utf-8", good)
	if w.Code != 200 || strings.Contains(w.Body.String(), "secret-pass") || strings.Contains(w.Body.String(), m.cfg.Credentials[0].PSK) {
		t.Fatal(w.Code, w.Body)
	}
	b, _ := os.ReadFile(m.path)
	if fi, _ := os.Stat(m.path); fi.Mode().Perm() != 0o600 || strings.Contains(string(b), "secret-pass") {
		t.Fatal("the password was stored, or others can read the file")
	}
	// A hostile name stays hex, so it cannot add lines to wpa_supplicant's settings.
	if c := supplicantConfig(m.cfg.Credentials[0], 5745); strings.Count(c, "psk=") != 1 || strings.Count(c, "\n") != 12 {
		t.Fatal(c)
	}
}

func TestKeyMatchesStandard(t *testing.T) { // IEEE 802.11i test vector
	c, err := credentials("IEEE", "password")
	if err != nil || c[0].PSK != "f42c6fc52df0ebef9ebb4b90b38a5f902e83fe1b135a70e23aed762e9710a12e" {
		t.Fatal(c, err)
	}
}

func TestParse(t *testing.T) {
	n := parseScan("BSS c2:74:26:00:00:01(on eth9)\n\tfreq: 5745.0\n\tsignal: -48.00 dBm\n\tSSID: Anna\\xe2\\x80\\x99s iPhone\n\tRSN:\t * Version: 1\n\t\t * Group cipher: CCMP\nBSS c2:74:26:00:00:02(on eth9)\n\tfreq: 2412\n\tSSID: \n")
	if len(n) != 2 || n[0] != (network{"Anna’s iPhone", 5745, -48, true}) || n[1].secure {
		t.Fatalf("%+v", n)
	}
	iw := "phy#0\n\tInterface wlan0\n\t\ttype AP\n\t\tchannel 149 (5745 MHz), width: 40 MHz\n\tInterface eth9\n\t\ttype managed\n\t\tchannel 36 (5180 MHz)\n"
	if parseHotspot(iw) != 5745 || parseHotspot(strings.Replace(iw, "AP", "managed", 1)) != 0 {
		t.Fatal("hotspot")
	}
	for in, want := range map[string]string{"d8:3a:dd:00:00:01\n": "da:3a:dd:00:00:01", "da:3a:dd:00:00:01": "de:3a:dd:00:00:01"} {
		if got, _ := secondAddress(in); got != want {
			t.Fatal(got)
		}
	}
}

func TestSDIOController(t *testing.T) {
	ctl, ok := sdioController("/sys/devices/platform/soc/fe300000.mmcnr/mmc_host/mmc1/mmc1:0001/mmc1:0001:1")
	if !ok || ctl != "/sys/devices/platform/soc/fe300000.mmcnr" {
		t.Fatal(ctl, ok)
	}
	if _, ok := sdioController("/sys/devices/pci0000:00/x"); ok {
		t.Fatal("accepted something that is not an SDIO controller")
	}
}
