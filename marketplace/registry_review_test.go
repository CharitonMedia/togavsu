package marketplace

import (
	"context"
	"net"
	"strings"
	"testing"

	shared "github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

type registryDNSFunc func(context.Context, string) ([]net.IPAddr, error)

func (f registryDNSFunc) LookupIPAddr(c context.Context, h string) ([]net.IPAddr, error) {
	return f(c, h)
}

func TestPublishRejectsUnsafeRegistryBeforeQueueing(t *testing.T) {
	e := newEnv(t)
	a := e.author("Registry", "registry@example.test")
	e.autoScan = false
	configure(t, e, func(c *Config) { c.AllowedInsecureRegistries = nil })
	for _, image := range []string{"postgres", "core/image", "supervisor/image", "localhost/image", "127.0.0.1/image", "registry.example/image"} {
		t.Run(image, func(t *testing.T) {
			e.m.registryResolver = registryDNSFunc(func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("10.0.0.1")}}, nil
			})
			manifest := map[string]any{"id": "registry-check", "name": "Registry check", "version": "1.0.0", "author": "Synthetic", "permissions": fixturePermissions(nil), "network": []any{}, "container": map[string]any{"image": image, "digest": "sha256:" + strings.Repeat("a", 64), "port": 8080}}
			body, err := modulekit.Archive(map[string][]byte{shared.ManifestName: fixtureManifest(manifest)})
			if err != nil {
				t.Fatal(err)
			}
			expectCode(t, e.publish(a, body, nil), 400, "validation")
			if st := snapshot(e); len(st.ScanQueue) != 0 || len(st.Listings) != 0 {
				t.Fatal("unsafe image queued")
			}
		})
	}
	// The same validation accepts a public answer, without relying on external DNS.
	e.m.registryResolver = registryDNSFunc(func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
	})
	expectCode(t, e.publish(a, pkg(t, "public-registry", "1.0.0"), nil), 202, "")
}
