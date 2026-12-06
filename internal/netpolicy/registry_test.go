package netpolicy

import (
	"context"
	"errors"
	"net"
	"testing"
)

type resolveFunc func(context.Context, string) ([]net.IPAddr, error)

func (f resolveFunc) LookupIPAddr(ctx context.Context, h string) ([]net.IPAddr, error) {
	return f(ctx, h)
}

func TestRegistryPolicy(t *testing.T) {
	for _, image := range []string{"postgres", "core/image", "supervisor/image", "postgres:5000/image", "localhost/image", "localhost:5000/image", "x.localhost/image", "127.0.0.1/image", "169.254.169.254/image", "[::1]:5000/image", "[2001:4860::1]/image", "https://example.com/image", "user@registry.example/image", "registry.example/image@sha256:abc"} {
		t.Run(image, func(t *testing.T) {
			r := resolveFunc(func(context.Context, string) ([]net.IPAddr, error) {
				t.Fatal("must reject before DNS")
				return nil, nil
			})
			if ValidateRegistry(context.Background(), image, nil, r) == nil {
				t.Fatal("unsafe image accepted")
			}
		})
	}
	for _, ip := range []string{"10.0.0.1", "172.16.0.1", "192.168.1.1", "127.0.0.1", "169.254.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0", "224.0.0.1", "::", "::1", "fe80::1", "fd00::1", "ff02::1", "::ffff:127.0.0.1", "64:ff9b::a00:1", "2002:7f00:1::1", "2001::1"} {
		t.Run(ip, func(t *testing.T) {
			r := resolveFunc(func(_ context.Context, h string) ([]net.IPAddr, error) {
				if h != "registry.example" {
					t.Fatal(h)
				}
				return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP(ip)}}, nil
			})
			if ValidateRegistry(context.Background(), "registry.example/image", nil, r) == nil {
				t.Fatal("mixed public/blocked DNS accepted")
			}
		})
	}
	for _, answer := range []struct {
		ips []net.IPAddr
		err error
	}{{nil, nil}, {nil, errors.New("DNS unavailable")}} {
		if ValidateRegistry(context.Background(), "registry.example/image", nil, resolveFunc(func(context.Context, string) ([]net.IPAddr, error) { return answer.ips, answer.err })) == nil {
			t.Fatal("missing DNS accepted")
		}
	}
	public := resolveFunc(func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("2001:4860:4860::8888")}}, nil
	})
	if err := ValidateRegistry(context.Background(), "registry.example:5000/repo/image:v1", nil, public); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"core:5000", "127.0.0.1:5000", "[::1]:5000", "registry.example"} {
		if err := ValidateInsecureRegistries([]string{host}); err != nil {
			t.Fatal(err)
		}
		if err := ValidateRegistry(context.Background(), host+"/image", []string{host}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, host := range []string{"*", "*.example.com", "https://registry.example", "user@registry.example", "registry.example/repo", "", "registry.example:99999"} {
		if ValidateInsecureRegistries([]string{host}) == nil {
			t.Fatalf("invalid override %q accepted", host)
		}
	}
	if ValidateRegistry(context.Background(), "core/image", []string{"core:5000"}, nil) == nil {
		t.Fatal("override matched a different port")
	}
}
