package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const fakeConf = `[Interface]
Address = 10.1.2.3/32,fd00::3/128
PrivateKey = priv=
MTU = 1320
DNS = 10.128.0.1, fd00::1
PostUp = touch /tmp/never

[Peer]
PublicKey = pub=
PresharedKey = psk=
Endpoint = 192.0.2.1:1637
`

func client(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	c := New("secret")
	c.Base, c.poll = s.URL+"/", time.Millisecond
	return c
}

func reply(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(body)) }
}

func TestErrorWithStatus200(t *testing.T) {
	c := client(t, reply(`{"error":"Wrong key"}`))
	if _, err := c.UserInfo(context.Background()); err == nil || !strings.Contains(err.Error(), "Wrong key") {
		t.Fatalf("err = %v", err)
	}
}

func TestRedirectDoesNotLeakKey(t *testing.T) {
	leaked := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked = true }))
	defer other.Close()
	c := client(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) })
	if _, err := c.UserInfo(context.Background()); err == nil || leaked {
		t.Fatalf("err = %v, leaked = %v", err, leaked)
	}
}

func TestKeyOnlyWhereNecessary(t *testing.T) {
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("API-KEY") != "" {
			t.Error("key sent to a public endpoint")
		}
		w.Write([]byte(`{"servers":[{"public_name":"A","currentload":5,"warning":null}]}`))
	})
	s, err := c.Servers(context.Background())
	if err != nil || len(s) != 1 || s[0].Load != 5 {
		t.Fatalf("%v %v", s, err)
	}
}

func TestGenerateRejectsOtherDevice(t *testing.T) {
	c := client(t, reply(fakeConf))
	if _, err := c.Generate(context.Background(), Device{Name: "x", IPv4: "10.9.9.9"}, "A"); err == nil {
		t.Fatal("accepted the keys of a different device")
	}
	got, err := c.Generate(context.Background(), Device{Name: "x", IPv4: "10.1.2.3"}, "A")
	if err != nil || got.PresharedKey != "psk=" || got.PrivateKey != "priv=" || len(got.DNS) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestAddDeviceNamesAndWaits(t *testing.T) {
	lists, named := 0, false
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		switch q := r.URL.Query(); q.Get("action") {
		case "add":
			w.Write([]byte(`{"id":"abc","result":"ok"}`))
		case "modify":
			named = q.Get("id") == "abc" && q.Get("name") == "pc"
			w.Write([]byte(`{"result":"ok"}`))
		default:
			lists++
			st := "create"
			if lists > 1 {
				st = "ready"
			}
			w.Write([]byte(`{"devices":[{"id":"abc","name":"pc","wireguard_ipv4":null,"status":"` + st + `"}]}`))
		}
	})
	d, err := c.AddDevice(context.Background(), "pc")
	if err != nil || !named || d.Status != "ready" || lists != 2 {
		t.Fatalf("%+v %v named=%v lists=%d", d, err, named, lists)
	}
}

func TestDisconnectNeedsFilter(t *testing.T) {
	c := client(t, func(http.ResponseWriter, *http.Request) { t.Error("request sent without a filter") })
	if _, err := c.Disconnect(context.Background(), ""); err == nil {
		t.Fatal("no error")
	}
}

// The API ignores unknown parameters and then ends all sessions, so the
// request must have exactly the documented filter.
func TestDisconnectFilter(t *testing.T) {
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "server=Kaveh" {
			t.Errorf("query %q", r.URL.RawQuery)
		}
		w.Write([]byte(`{"sessions_disconnected":2,"result":"ok"}`))
	})
	if n, err := c.Disconnect(context.Background(), "Kaveh"); n != 2 || err != nil {
		t.Fatal(n, err)
	}
}

func TestFindDeviceMissing(t *testing.T) {
	c := client(t, reply(`{"devices":[]}`))
	if _, err := c.FindDevice(context.Background(), "x"); !errors.Is(err, ErrNoDevice) {
		t.Fatal(err)
	}
}

func TestValidPort(t *testing.T) {
	if !ValidPort(3, 51820) || ValidPort(1, 51820) || ValidPort(1, 443) {
		t.Fatal("wrong port table")
	}
}

func TestReadIsTriedAgain(t *testing.T) {
	var n atomic.Int32
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			panic(http.ErrAbortHandler) // The connection breaks.
		}
		w.Write([]byte(`{"ip":"192.0.2.1"}`))
	})
	if e, err := c.WhatIsMyIP(context.Background()); err != nil || e.IP == "" || n.Load() != 2 {
		t.Fatal(e, err, n.Load())
	}
}

func TestChangeIsNotTriedAgain(t *testing.T) {
	var n atomic.Int32
	c := client(t, func(http.ResponseWriter, *http.Request) { n.Add(1); panic(http.ErrAbortHandler) })
	if err := c.DeleteDevice(context.Background(), "x"); err == nil || n.Load() != 1 {
		t.Fatal(err, n.Load())
	}
	if _, err := c.Disconnect(context.Background(), "x"); err == nil || n.Load() != 2 {
		t.Fatal(err, n.Load())
	}
	if err := c.DeleteDevice(context.Background(), ""); err == nil || n.Load() != 2 {
		t.Fatal("request without an id")
	}
}

func TestRenewWaitsForNewKeys(t *testing.T) {
	lists := 0
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("action") == "renew" {
			w.Write([]byte(`{"result":"ok"}`))
			return
		}
		lists++
		count := "0" // The old state stays visible for some time.
		if lists == 3 {
			count = "1"
		}
		w.Write([]byte(`{"devices":[{"id":"abc","status":"ready","renew_counter":` + count + `}]}`))
	})
	if err := c.RenewDevice(context.Background(), Device{ID: "abc"}); err != nil || lists != 3 {
		t.Fatal(err, lists)
	}
}

func TestFindsOnlySOCKS(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	answer := make(chan []byte, 2)
	answer <- []byte{5, 0}
	answer <- []byte("HT")
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Read(make([]byte, 3))
			conn.Write(<-answer)
			conn.Close()
		}
	}()
	if !isSOCKS(ln.Addr().String()) || isSOCKS(ln.Addr().String()) {
		t.Error("wrong detection")
	}
}

// If Tor fails, the key must not go to the normal address by itself.
func TestOnionFailureStaysOnTor(t *testing.T) {
	c := client(t, func(http.ResponseWriter, *http.Request) { t.Error("request to the normal address") })
	c.UseOnion("127.0.0.1:1")
	if _, err := c.UserInfo(context.Background()); !errors.Is(err, ErrOnion) {
		t.Fatal(err)
	}
}
