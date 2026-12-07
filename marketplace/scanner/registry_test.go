package scanner

import (
	"context"
	"net"
	"os"
	"testing"
)

type registryDNSFunc func(context.Context, string) ([]net.IPAddr, error)

func (f registryDNSFunc) LookupIPAddr(c context.Context, h string) ([]net.IPAddr, error) {
	return f(c, h)
}

func TestScannerRefusesUnsafeRegistryBeforeTools(t *testing.T) {
	s := fixture(t, "clean")
	s.settings.AllowedInsecureRegistries = nil
	for _, image := range []string{"postgres/image", "core/image", "supervisor/image", "localhost/image", "127.0.0.1/image", "registry.example/image"} {
		t.Run(image, func(t *testing.T) {
			s.settings.RegistryResolver = registryDNSFunc(func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("169.254.169.254")}}, nil
			})
			before, _ := os.ReadFile(os.Getenv("CALLS"))
			result := s.Scan(context.Background(), []byte("pkg"), image, testDigest)
			if result.Verdict != "error" {
				t.Fatalf("unsafe image scanned: %+v", result)
			}
			after, _ := os.ReadFile(os.Getenv("CALLS"))
			if string(before) != string(after) {
				t.Fatal("scanner ran a tool for an unsafe host")
			}
			assertCleanup(t, s)
		})
	}
	s.settings.RegistryResolver = registryDNSFunc(func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
	})
	if result := s.Scan(context.Background(), []byte("pkg"), "registry.example/image", testDigest); result.Verdict != "clean" || !result.Image.Available {
		t.Fatalf("public registry rejected: %+v", result)
	}
	s.settings.RegistryResolver = nil
	s.settings.AllowedInsecureRegistries = []string{"local.invalid"}
	if result := s.Scan(context.Background(), []byte("pkg"), "local.invalid/test", testDigest); result.Verdict != "clean" {
		t.Fatal(result)
	}
}
