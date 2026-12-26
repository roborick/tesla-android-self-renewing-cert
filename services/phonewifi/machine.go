package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// radio is everything that touches the Pi, so the decisions can be tested without one.
type radio interface {
	Ready() bool            // the normal hotspot is up
	Leftover() bool         // an earlier run did not clean up
	Enter() error           // free the Wi-Fi client; the hotspot is down afterwards
	Leave() error           // back to the normal setup, normal hotspot running
	Hotspot(freq int) error // (re)start the hotspot, on the owner's channel if 0
	HotspotFreq() int       // 0 if it is not running
	Scan(freqs ...int) ([]network, error)
	WakeCable()                        // retry wired links Android gave up on
	Join(c credential, freq int) error // start trying
	Joined() (ok, keyRefused bool)
	Drop()                         // stop trying, or disconnect
	Internet() (phone, cable bool) // which links have an address
	Bounce()                       // make Android look at the phone link again
}

type config struct {
	Enabled     bool         `json:"enabled"`
	Name        string       `json:"name"`
	Credentials []credential `json:"credentials"`
	Freq        int          `json:"freq"` // where the phone was last time
	// Starts since the last one that worked. Kept across restarts, because someone who loses the
	// Pi's Wi-Fi pulls the plug, and it must not be taken away again on every start.
	Starts int `json:"starts,omitempty"`
}

type request struct {
	Enabled  bool   `json:"enabled"`
	Name     string `json:"name"`
	Password string `json:"password,omitempty"`
}

type status struct {
	Enabled bool     `json:"enabled"`
	Name    string   `json:"name"`
	State   string   `json:"state"`
	Message string   `json:"message"`
	Seen    []string `json:"seen"` // names nearby, only while looking for the phone
}

const (
	joinWait  = 14 * time.Second
	joinTries = 4
	lostAfter = 20 * time.Second
	// Looking everywhere takes the radio off the car's channel for a few seconds.
	lookBusy = 5 * time.Minute
	maxFails = 3
)

type machine struct {
	r       radio
	path    string
	mu      sync.Mutex // cfg and st
	cfg     config
	st      status
	changed chan struct{}
	now     func() time.Time
	sleep   func(time.Duration) bool // false if the settings changed meanwhile

	entered     bool
	restoring   bool // the normal hotspot still has to come back
	restores    int  // failed tries at that
	failures    int
	joined      bool
	joinFails   int
	lookSince   time.Time
	lastFull    time.Time
	lostSince   time.Time
	wakes       int // tries left to bring a wired link back after losing the phone
	lastWake    time.Time
	noAddrSince time.Time
	apDownSince time.Time
	blocked     map[int]bool // the hotspot would not start there
}

func newMachine(dir string, r radio) (*machine, error) {
	m := &machine{r: r, path: filepath.Join(dir, "config.json"), changed: make(chan struct{}, 1), now: time.Now}
	m.sleep = func(d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
			return true
		case <-m.changed:
			m.poke()
			return false
		}
	}
	b, err := os.ReadFile(m.path)
	if err == nil {
		err = json.Unmarshal(b, &m.cfg)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("settings unreadable, starting switched off: %v", err)
		m.cfg = config{}
	}
	m.set("off", "Not using a phone.")
	return m, nil
}

func (m *machine) poke() {
	select {
	case m.changed <- struct{}{}:
	default:
	}
}

func (m *machine) config() config {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg
}

func (m *machine) set(state, message string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.st.State != state || m.st.Message != message {
		log.Printf("%s: %s", state, message)
	}
	m.st = status{State: state, Message: message}
}

// save is called with mu held.
func (m *machine) save(c config) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tmp := m.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	err = errors.Join(err, f.Sync(), f.Close())
	if err == nil {
		err = os.Rename(tmp, m.path)
	}
	if err == nil {
		m.cfg = c
	}
	return err
}

func (m *machine) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+apiPath, func(w http.ResponseWriter, _ *http.Request) { m.writeStatus(w) })
	mux.HandleFunc("POST "+apiPath, func(w http.ResponseWriter, r *http.Request) {
		if t, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); t != "application/json" {
			http.Error(w, "send JSON", http.StatusUnsupportedMediaType)
			return
		}
		var q request
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&q); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if err := m.apply(q); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		m.writeStatus(w)
	})
	return mux
}

func (m *machine) writeStatus(w http.ResponseWriter) {
	m.mu.Lock()
	s := m.st
	s.Enabled, s.Name = m.cfg.Enabled, m.cfg.Name
	m.mu.Unlock()
	if s.Seen == nil {
		s.Seen = []string{}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(s)
}

func (m *machine) apply(q request) error {
	name := strings.TrimSpace(q.Name)
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.cfg
	switch {
	case !q.Enabled:
		c.Enabled, c.Starts = false, 0
	case q.Password == "" && len(c.Credentials) > 0 && (name == "" || name == c.Name):
		c.Enabled, c.Starts = true, 0
	default:
		creds, err := credentials(name, q.Password)
		if err != nil {
			return err
		}
		c = config{Enabled: true, Name: name, Credentials: creds}
	}
	if err := m.save(c); err != nil {
		log.Printf("could not save: %v", err)
		return errors.New("the Pi could not save the settings")
	}
	if c.Enabled {
		m.st = status{State: "starting", Message: "Starting. The Pi's Wi-Fi restarts, so the car may drop off it for up to a minute."}
	} else {
		m.st = status{State: "stopping", Message: "Switching back to the normal Wi-Fi setup."}
	}
	m.poke()
	return nil
}

func (m *machine) loop(stop <-chan os.Signal) {
	if m.r.Leftover() {
		log.Print("cleaning up after an earlier run")
		m.restoring = true
	}
	for {
		wait := m.step()
		t := time.NewTimer(wait)
		select {
		case <-t.C:
		case <-m.changed:
			m.reset()
		case <-stop:
			if m.entered || m.restoring {
				m.r.Leave()
			}
			return
		}
		t.Stop()
	}
}

// reset forgets what was learned with the old settings.
func (m *machine) reset() {
	m.failures, m.joinFails, m.blocked = 0, 0, nil
	m.lookSince, m.lastFull = time.Time{}, time.Time{}
	if m.joined {
		m.r.Drop()
		m.joined = false
	}
}

// restore gives the car its normal hotspot back. Until that has worked, nothing else happens.
func (m *machine) restore() time.Duration {
	m.entered, m.joined, m.restoring = false, false, true
	if err := m.r.Leave(); err != nil {
		log.Printf("restore: %v", err)
	}
	if m.r.HotspotFreq() != 0 {
		m.restoring, m.restores = false, 0
		return 0
	}
	m.restores++
	m.set("error", "The Pi's normal Wi-Fi is not back yet. Still trying. If this takes more than a few minutes, restart the Pi.")
	return min(time.Duration(m.restores)*10*time.Second, time.Minute)
}

// fail counts a failed start and goes back to the normal hotspot. After the last one the feature
// is switched off first, so that a restart helps even if the hotspot does not come back now.
func (m *machine) fail() time.Duration {
	m.failures++
	if m.failures >= maxFails {
		m.giveUp()
	}
	return max(m.restore(), 10*time.Second)
}

func (m *machine) giveUp() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.changed) > 0 {
		return // the owner has just changed the settings
	}
	m.failures = maxFails
	c := m.cfg
	c.Enabled, c.Starts = false, 0
	if err := m.save(c); err != nil {
		log.Printf("could not save: %v", err)
		m.cfg = c
	}
	log.Print("switched off after repeated failures")
}

func (m *machine) setStarts(n int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cfg.Starts == n {
		return nil
	}
	c := m.cfg
	c.Starts = n
	return m.save(c)
}

// step does the next thing and says how long to wait before the one after.
func (m *machine) step() time.Duration {
	c := m.config()
	if m.restoring || !c.Enabled && m.entered {
		if wait := m.restore(); wait > 0 {
			return wait
		}
	}
	switch {
	case !c.Enabled && m.failures >= maxFails:
		m.set("error", "This did not work on this Pi, so it was switched off and the normal Wi-Fi is back. Turn it on to try again.")
		return time.Hour
	case !c.Enabled:
		m.set("off", "Not using a phone.")
		return time.Hour
	case !m.entered && c.Starts >= maxFails:
		log.Print("the last starts did not finish")
		m.giveUp()
		return 0
	case !m.entered:
		return m.enter(c)
	case m.joined:
		return m.watch()
	}
	return m.look(c)
}

func (m *machine) enter(c config) time.Duration {
	m.set("starting", "Starting. The Pi's Wi-Fi restarts, so the car may drop off it for up to a minute.")
	// At boot, let the normal hotspot come up first: the settings service starts it.
	for i := 0; i < 45 && !m.r.Ready(); i++ {
		if !m.sleep(2 * time.Second) {
			return 0
		}
	}
	if !m.sleep(3 * time.Second) {
		return 0
	}
	if err := m.setStarts(c.Starts + 1); err != nil {
		// Without this record a failed start could repeat after every restart.
		log.Printf("could not save: %v", err)
		m.set("error", "The Pi could not save its settings, so the normal Wi-Fi was left alone.")
		return time.Minute
	}
	err := m.r.Enter()
	if err == nil {
		// Starting where the phone was last time saves the car a reconnect.
		if _, _, _, ok := channel(c.Freq); !ok {
			c.Freq = 0
		}
		if err = m.r.Hotspot(c.Freq); err != nil && c.Freq != 0 {
			err = m.r.Hotspot(0)
		}
	}
	if err != nil {
		log.Printf("enter: %v", err)
		return m.fail()
	}
	if err := m.setStarts(0); err != nil {
		log.Printf("could not save: %v", err)
	}
	m.entered, m.lookSince, m.lastFull = true, m.now(), time.Time{}
	return 0
}

func (m *machine) look(c config) time.Duration {
	now := m.now()
	if m.lookSince.IsZero() {
		m.lookSince = now
	}
	if m.r.HotspotFreq() == 0 {
		log.Print("the hotspot is down, starting it")
		if err := m.r.Hotspot(0); err != nil {
			log.Printf("hotspot: %v", err)
			return m.fail()
		}
	}
	if m.wakes > 0 && now.Sub(m.lastWake) >= 15*time.Second {
		m.wakes--
		m.lastWake = now
		if _, cable := m.r.Internet(); cable {
			m.wakes = 0
		} else {
			m.r.WakeCable()
		}
	}
	quick, full := 10*time.Second, 30*time.Second
	if now.Sub(m.lookSince) > lookBusy {
		quick, full = 20*time.Second, 5*time.Minute
	}
	// Phones use 5745 and 2437 most; the short list hardly disturbs the car.
	freqs := []int{5745, 2437}
	if c.Freq != 0 && !slices.Contains(freqs, c.Freq) {
		freqs = append(freqs, c.Freq)
	}
	everywhere := now.Sub(m.lastFull) >= full
	if everywhere {
		freqs, m.lastFull = nil, now
	}
	nets, err := m.r.Scan(freqs...)
	if err != nil {
		log.Printf("scan: %v", err)
		return 5 * time.Second
	}
	usable := func(freq int) bool {
		_, _, _, ok := channel(freq)
		return ok && !m.blocked[freq]
	}
	// A phone can be on two bands at once: one the Pi can share comes before a stronger one.
	better := func(a, b *network) bool {
		if usable(a.freq) != usable(b.freq) {
			return usable(a.freq)
		}
		return a.signal > b.signal
	}
	var best *network
	var cred credential
	for i, n := range nets {
		for _, k := range c.Credentials {
			if hex.EncodeToString([]byte(n.ssid)) == k.SSID && (best == nil || better(&nets[i], best)) {
				best, cred = &nets[i], k
			}
		}
	}
	if best == nil {
		m.mu.Lock()
		seen := m.st.Seen
		m.mu.Unlock()
		if everywhere {
			seen = names(nets)
		}
		if m.joinFails == 0 {
			m.set("searching", "Looking for the phone. On an iPhone, open Settings > Personal Hotspot and leave that screen open.")
		}
		m.mu.Lock()
		m.st.Seen = seen
		m.mu.Unlock()
		return quick
	}
	if !best.secure {
		m.set("searching", "The phone's hotspot has no password. Set one on the phone, then enter it here.")
		return full
	}
	if !usable(best.freq) {
		if best.freq < 3000 {
			m.set("searching", "The phone's hotspot is on 2.4 GHz, which the Pi cannot share. On an iPhone, turn off Maximize Compatibility. On Android, set the hotspot to 5 GHz or turn off Extend compatibility.")
		} else {
			m.set("searching", "The phone is on a channel the Pi cannot share. Turn the phone's hotspot off and on.")
		}
		return full
	}
	if m.r.HotspotFreq() != best.freq {
		m.set("joining", "Found the phone. Moving the Pi's Wi-Fi to the same channel; the car may drop off it for a moment.")
		if err := m.r.Hotspot(best.freq); err != nil {
			log.Printf("hotspot on %d MHz: %v", best.freq, err)
			if m.blocked == nil {
				m.blocked = map[int]bool{}
			}
			m.blocked[best.freq] = true
			return 0 // the next look starts the hotspot on the owner's channel
		}
	}
	return m.join(c, cred, best.freq)
}

func (m *machine) join(c config, cred credential, freq int) time.Duration {
	if m.joinFails == 0 {
		m.set("joining", "Found the phone. Connecting.")
	}
	refused := false
	for range joinTries {
		if err := m.r.Join(cred, freq); err != nil {
			log.Printf("join: %v", err)
			break
		}
		for end := m.now().Add(joinWait); m.now().Before(end); {
			if !m.sleep(time.Second) {
				return 0
			}
			ok, key := m.r.Joined()
			refused = refused || key
			if !ok {
				continue
			}
			m.joined, m.joinFails = true, 0
			m.lostSince, m.apDownSince, m.noAddrSince = time.Time{}, time.Time{}, time.Time{}
			m.mu.Lock()
			if m.cfg.Freq != freq && m.cfg.Name == c.Name {
				k := m.cfg
				k.Freq = freq
				if err := m.save(k); err != nil {
					log.Printf("could not save: %v", err)
				}
			}
			m.mu.Unlock()
			m.set("joining", "Connected to the phone. Waiting for internet.")
			return time.Second
		}
	}
	m.r.Drop()
	m.joinFails++
	if refused {
		m.set("problem", "The phone refused the connection. Check the password. Still trying.")
	} else {
		m.set("problem", "Found the phone but could not connect. Move it closer to the Pi. Still trying.")
	}
	if m.joinFails > 3 {
		return time.Minute
	}
	return 5 * time.Second
}

func (m *machine) watch() time.Duration {
	const every = 5 * time.Second
	now := m.now()
	if m.r.HotspotFreq() == 0 {
		if m.apDownSince.IsZero() {
			m.apDownSince = now
		} else if now.Sub(m.apDownSince) >= 2*every {
			m.lose("the hotspot stopped")
			return 0
		}
		return every
	}
	m.apDownSince = time.Time{}
	if ok, _ := m.r.Joined(); !ok {
		if m.lostSince.IsZero() {
			m.lostSince = now
		}
		if now.Sub(m.lostSince) >= lostAfter {
			m.lose("the phone went away")
			return 0
		}
		return every
	}
	m.lostSince = time.Time{}
	phone, cable := m.r.Internet()
	switch {
	case phone && !cable:
		m.noAddrSince = time.Time{}
		m.set("connected", "The Pi is using the phone's internet.")
	case cable:
		m.noAddrSince = time.Time{}
		m.set("connected", "Connected to the phone. The Pi is using its cable or modem while that works.")
	case m.noAddrSince.IsZero():
		m.noAddrSince = now
	case now.Sub(m.noAddrSince) >= 4*every:
		// Android gave this link up while another one worked and only looks again when it restarts.
		m.set("joining", "Connected to the phone. Waiting for internet.")
		m.r.Bounce()
		m.noAddrSince = m.now()
	}
	return every
}

func (m *machine) lose(why string) {
	log.Print(why)
	m.r.Drop()
	m.joined = false
	m.lookSince, m.lastFull = m.now(), time.Time{}
	m.wakes, m.lastWake = 3, m.now()
}

func names(nets []network) []string {
	slices.SortStableFunc(nets, func(a, b network) int { return int(b.signal - a.signal) })
	var out []string
	for _, n := range nets {
		s := strings.ToValidUTF8(strings.Trim(n.ssid, "\x00"), "")
		if s != "" && n.secure && !slices.Contains(out, s) && len(out) < 15 {
			out = append(out, s)
		}
	}
	return out
}
