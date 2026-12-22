// fakecf mimics the Cloudflare and DuckDNS calls certd makes, backed by pebble-challtestsrv.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
)

func main() {
	mgmt := os.Args[1]
	var mu sync.Mutex
	records := map[string]string{}
	post := func(path string, v any) error {
		b, _ := json.Marshal(v)
		r, err := http.Post(mgmt+path, "application/json", bytes.NewReader(b))
		if err == nil {
			r.Body.Close()
		}
		return err
	}
	http.HandleFunc("/zones/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer good-token" {
			w.WriteHeader(403)
			fmt.Fprint(w, `{"success":false,"errors":[{"code":10000,"message":"Authentication error"}]}`)
			return
		}
		if r.Method == http.MethodPost {
			var in struct{ Name, Content string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			id := fmt.Sprint(len(records) + 1)
			records[id] = in.Name + "."
			if err := post("/set-txt", map[string]string{"host": in.Name + ".", "value": strings.Trim(in.Content, `"`)}); err != nil {
				log.Print(err)
			}
			log.Printf("ADD %s", in.Name)
			fmt.Fprintf(w, `{"success":true,"errors":[],"result":{"id":%q}}`, id)
			return
		}
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if err := post("/clear-txt", map[string]string{"host": records[id]}); err != nil {
			log.Print(err)
		}
		log.Printf("DEL %s", strings.TrimSuffix(records[id], "."))
		fmt.Fprint(w, `{"success":true,"errors":[],"result":{}}`)
	})
	http.HandleFunc("/update", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("token") != "good-token" {
			fmt.Fprint(w, "KO")
			return
		}
		base := q.Get("domains") + ".duckdns.org."
		for _, h := range []string{"_acme-challenge." + base, "_acme-challenge.fullscreen." + base} {
			var err error
			if q.Get("clear") == "true" {
				err = post("/clear-txt", map[string]string{"host": h})
			} else if v := q.Get("txt"); v != "" {
				err = post("/clear-txt", map[string]string{"host": h})
				err = errors.Join(err, post("/set-txt", map[string]string{"host": h, "value": v}))
			}
			if err != nil {
				log.Print(err)
			}
		}
		log.Printf("DUCK ip=%s txt=%t clear=%s", q.Get("ip"), q.Has("txt"), q.Get("clear"))
		fmt.Fprint(w, "OK")
	})
	log.Fatal(http.ListenAndServe(":8099", nil))
}
