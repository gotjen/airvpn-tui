package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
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
