package main

import (
	"crypto/pbkdf2"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// credential is one spelling of the phone's network name with the key that belongs to it.
// The password itself is never stored; the key only opens this one network.
type credential struct {
	SSID string `json:"ssid"` // hex
	PSK  string `json:"psk"`  // hex
}

// An iPhone is called "Anna’s iPhone" with a curly apostrophe, which most keyboards do not type.
func spellings(name string) []string {
	all := []string{name}
	for _, r := range [][2]string{{"'", "’"}, {"’", "'"}} {
		if s := strings.ReplaceAll(name, r[0], r[1]); s != name {
			all = append(all, s)
		}
	}
	return all
}

func credentials(name, password string) ([]credential, error) {
	if name == "" || !utf8.ValidString(name) {
		return nil, errors.New("enter the name of the phone's hotspot")
	}
	if len(password) < 8 || len(password) > 63 {
		return nil, errors.New("a hotspot password has 8 to 63 characters")
	}
	for _, c := range []byte(password) {
		if c < 0x20 || c > 0x7e {
			return nil, errors.New("the password can only have plain letters, digits and symbols; change it on the phone")
		}
	}
	var out []credential
	for _, s := range spellings(name) {
		if len(s) > 32 {
			continue
		}
		key, err := pbkdf2.Key(sha1.New, password, []byte(s), 4096, 32)
		if err != nil {
			return nil, err
		}
		out = append(out, credential{hex.EncodeToString([]byte(s)), hex.EncodeToString(key)})
	}
	if out == nil {
		return nil, errors.New("that network name is too long")
	}
	return out, nil
}

type network struct {
	ssid   string // raw bytes
	freq   int
	signal float64
	secure bool
}

var escaped = regexp.MustCompile(`\\x[0-9a-fA-F]{2}|\\\\`)

func unescape(s string) string {
	return escaped.ReplaceAllStringFunc(s, func(e string) string {
		if e == `\\` {
			return `\`
		}
		b, _ := hex.DecodeString(e[2:])
		return string(b)
	})
}

// parseScan reads the output of "iw dev <iface> scan".
func parseScan(out string) []network {
	var all []network
	var n *network
	for line := range strings.Lines(out) {
		line = strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(line, "BSS ") {
			all = append(all, network{signal: -100})
			n = &all[len(all)-1]
			continue
		}
		if n == nil {
			continue
		}
		key, value, ok := strings.Cut(strings.TrimPrefix(line, "\t"), ":")
		if !ok {
			continue
		}
		switch key {
		case "freq":
			f, _ := strconv.ParseFloat(strings.TrimSpace(value), 64)
			n.freq = int(f)
		case "signal":
			if f := strings.Fields(value); len(f) > 0 {
				n.signal, _ = strconv.ParseFloat(f[0], 64)
			}
		case "SSID":
			n.ssid = unescape(strings.TrimPrefix(value, " "))
		case "RSN", "WPA":
			n.secure = true
		}
	}
	return all
}

// channel returns the hotspot settings for sharing a frequency: Tesla Android's band type,
// channel and channel width. The radio has one channel at a time, so the Pi's hotspot has to
// use the phone's. Channels where radar has priority cannot carry a hotspot. Neither can 2.4 GHz:
// this Android always asks for a 40 MHz channel there, which the Pi's Wi-Fi driver refuses.
func channel(freq int) (band, ch, width int, ok bool) {
	switch {
	case freq >= 5180 && freq <= 5240, freq >= 5745 && freq <= 5805:
		return 2, (freq - 5000) / 5, 3, true
	case freq == 5825:
		return 2, 165, 2, true
	}
	return 0, 0, 0, false
}
