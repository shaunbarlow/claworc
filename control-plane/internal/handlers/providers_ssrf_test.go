package handlers

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDialValidatedIPs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ips    []string
		want   string
		reject bool
	}{
		{"ipv4 rebinding", []string{"93.184.216.34"}, "93.184.216.34:443", false},
		{"ipv6 rebinding", []string{"2001:4860:4860::8888"}, "[2001:4860:4860::8888]:443", false},
		{"mixed ipv4", []string{"93.184.216.34", "127.0.0.1"}, "", true},
		{"mixed ipv6", []string{"2001:4860:4860::8888", "::1"}, "", true},
		{"mixed shared network", []string{"93.184.216.34", "100.64.0.1"}, "", true},
		{"mapped internal", []string{"::ffff:127.0.0.1"}, "", true},
		{"mapped public", []string{"::ffff:93.184.216.34"}, "93.184.216.34:443", false},
		{"private", []string{"10.0.0.1"}, "", true},
		{"empty", nil, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookups := 0
			lookup := func(_ context.Context, host string) ([]net.IPAddr, error) {
				lookups++
				if host != "provider.example" {
					t.Fatalf("unexpected host %q", host)
				}
				if lookups > 1 {
					return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
				}
				var result []net.IPAddr
				for _, s := range tc.ips {
					result = append(result, net.IPAddr{IP: net.ParseIP(s)})
				}
				return result, nil
			}
			var dialed string
			var peer net.Conn
			dial := func(_ context.Context, _, addr string) (net.Conn, error) {
				dialed = addr
				c, p := net.Pipe()
				peer = p
				return c, nil
			}
			c, err := dialValidatedIPs(context.Background(), "tcp", "provider.example:443", lookup, dial)
			if c != nil {
				c.Close()
				peer.Close()
			}
			if (err != nil) != tc.reject || lookups != 1 || dialed != tc.want {
				t.Fatalf("error %v, lookups %d, dialed %q", err, lookups, dialed)
			}
		})
	}
}

func TestProviderIPPolicy(t *testing.T) {
	for _, tc := range []struct {
		ip      string
		allowed bool
	}{
		{"8.8.8.8", true}, {"1.1.1.1", true}, {"93.184.216.34", true},
		{"100.63.255.255", true}, {"100.64.0.0", false}, {"100.127.255.255", false}, {"100.128.0.0", true},
		{"0.1.2.3", false}, {"10.0.0.1", false}, {"127.1.2.3", false},
		{"169.254.169.254", false}, {"172.16.0.1", false}, {"192.168.1.1", false},
		{"192.0.0.9", false}, {"192.0.2.1", false}, {"192.88.99.1", false},
		{"198.18.0.1", false}, {"198.51.100.1", false}, {"203.0.113.1", false},
		{"224.0.0.1", false}, {"239.255.255.255", false}, {"240.0.0.1", false}, {"255.255.255.255", false},
		{"::ffff:100.64.0.1", false}, {"::ffff:8.8.8.8", true},
		{"2001:4860:4860::8888", true}, {"2606:4700:4700::1111", true},
		{"::", false}, {"::1", false}, {"fe80::1", false}, {"fc00::1", false}, {"ff02::1", false},
		{"64:ff9b::a00:1", false}, {"2001::1", false}, {"2001:db8::1", false},
		{"2002:0a00:1::1", false}, {"3fff::1", false},
	} {
		t.Run(tc.ip, func(t *testing.T) {
			if got := providerIPAllowed(net.IPAddr{IP: net.ParseIP(tc.ip)}); got != tc.allowed {
				t.Errorf("allowed = %v, want %v", got, tc.allowed)
			}
		})
	}
	for _, ip := range []net.IPAddr{{}, {IP: net.IP{1, 2, 3}}, {IP: net.ParseIP("2001:4860:4860::8888"), Zone: "eth0"}} {
		if providerIPAllowed(ip) {
			t.Errorf("invalid or zoned address allowed: %v", ip)
		}
	}
}

func TestDialValidatedIPsFallback(t *testing.T) {
	var calls []string
	lookup := func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}, {IP: net.ParseIP("2001:4860:4860::8888")}}, nil
	}
	dial := func(_ context.Context, _, addr string) (net.Conn, error) {
		calls = append(calls, addr)
		return nil, fmt.Errorf("unreachable")
	}
	_, err := dialValidatedIPs(context.Background(), "tcp", "provider.example:443", lookup, dial)
	if err == nil || strings.Join(calls, ",") != "93.184.216.34:443,[2001:4860:4860::8888]:443" {
		t.Fatalf("calls %v, error %v", calls, err)
	}
}

func TestDialValidatedIPsStalledFirstAddress(t *testing.T) {
	lookup := func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}, {IP: net.ParseIP("8.8.8.8")}}, nil
	}
	calls := 0
	var peer net.Conn
	dial := func(ctx context.Context, _, addr string) (net.Conn, error) {
		calls++
		if calls == 1 {
			if addr != "93.184.216.34:443" {
				t.Fatalf("first address: %s", addr)
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if addr != "8.8.8.8:443" {
			t.Fatalf("fallback address: %s", addr)
		}
		c, p := net.Pipe()
		peer = p
		return c, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := dialValidatedIPs(ctx, "tcp", "provider.example:443", lookup, dial)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	defer peer.Close()
	if calls != 2 || ctx.Err() != nil {
		t.Fatalf("calls %d, parent error %v", calls, ctx.Err())
	}
}

func TestProviderProbeRefusesRedirects(t *testing.T) {
	for _, header := range []string{"x-api-key", "x-goog-api-key"} {
		for _, target := range []string{"same-origin", "cross-origin", "downgrade"} {
			t.Run(header+"/"+target, func(t *testing.T) {
				received := make(chan string, 1)
				destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					received <- r.Header.Get(header)
				}))
				defer destination.Close()
				var source *httptest.Server
				source = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/destination" {
						received <- r.Header.Get(header)
						return
					}
					location := destination.URL
					if target == "same-origin" {
						location = source.URL + "/destination"
					}
					if target == "cross-origin" {
						location = "https://other.example/destination"
					}
					http.Redirect(w, r, location, http.StatusFound)
				}))
				defer source.Close()
				client := *providerProbeClient
				client.Transport = source.Client().Transport
				req, err := http.NewRequest(http.MethodGet, source.URL, nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set(header, "secret")
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if resp.StatusCode != http.StatusFound {
					t.Fatalf("status %d", resp.StatusCode)
				}
				select {
				case key := <-received:
					t.Fatalf("redirect followed, key %q", key)
				default:
				}
			})
		}
	}
}

func TestProviderRedirectValidatesEachHost(t *testing.T) {
	for _, unsafe := range []bool{false, true} {
		t.Run(fmt.Sprintf("unsafe=%v", unsafe), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Host == "first.example" {
					http.Redirect(w, r, "http://second.example/final", http.StatusFound)
					return
				}
				fmt.Fprint(w, "ok")
			}))
			defer server.Close()
			var lookups, dialed []string
			lookup := func(_ context.Context, host string) ([]net.IPAddr, error) {
				lookups = append(lookups, host)
				if unsafe && host == "second.example" {
					return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
				}
				return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
			}
			transport := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return dialValidatedIPs(ctx, network, addr, lookup, func(ctx context.Context, network, addr string) (net.Conn, error) {
					dialed = append(dialed, addr)
					return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
				})
			}}
			defer transport.CloseIdleConnections()
			resp, err := (&http.Client{Transport: transport}).Get("http://first.example/start")
			if resp != nil {
				resp.Body.Close()
			}
			if (err != nil) != unsafe || strings.Join(lookups, ",") != "first.example,second.example" {
				t.Fatalf("lookups %v, error %v", lookups, err)
			}
			want := 2
			if unsafe {
				want = 1
			}
			if len(dialed) != want {
				t.Fatalf("dialed = %v", dialed)
			}
		})
	}
}

func TestProviderDialPreservesTLSHostname(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }))
	defer server.Close()
	// The httptest certificate is valid for example.com; trust it without disabling verification.
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		lookup := func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
		}
		return dialValidatedIPs(ctx, network, addr, lookup, func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr != "93.184.216.34:443" {
				t.Errorf("dialed %q", addr)
			}
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		})
	}}
	defer transport.CloseIdleConnections()
	resp, err := (&http.Client{Transport: transport}).Get("https://example.com/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}
