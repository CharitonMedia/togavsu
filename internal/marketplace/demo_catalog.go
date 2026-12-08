package marketplace

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/bootstrap"
	"github.com/CharitonMedia/togavsu/internal/demo"
)

// The public demo has no route to the internet, so a demo build's client reads the
// marketplace from signed package files the host puts in one folder
// (TOGAVSU_DEMO_CATALOG) instead of from modules.marketplace_address. Each file is a
// listing with one version. Listing one checks no signature; installing one verifies it
// like any download, and the module runtime refuses every listing but the one a visitor
// may install (demo.VisitorInstallable). The demo publishes no flags, pulls or keys.

type demoEntry struct {
	listing Listing
	pkg     SignedPackage
}

// demoCatalog reads the folder's *.signed.json files. A file that isn't a readable
// signed package, names a module another file already lists, or names one of the
// modules the demo preloads (they are installed at every reset and never updated
// here), is left out.
func demoCatalog() ([]demoEntry, error) {
	dir := bootstrap.DemoCatalog()
	if dir == "" {
		return nil, ErrNotConfigured
	}
	names, err := filepath.Glob(filepath.Join(dir, "*.signed.json"))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	sort.Strings(names)
	seen := map[string]bool{}
	out := []demoEntry{}
	for _, name := range names {
		e, err := readDemoEntry(name)
		if err != nil || seen[e.listing.ID] || demo.PreloadedModule(e.listing.ID) {
			continue
		}
		seen[e.listing.ID] = true
		out = append(out, e)
	}
	return out, nil
}

func readDemoEntry(name string) (demoEntry, error) {
	f, err := os.Open(name)
	if err != nil {
		return demoEntry{}, err
	}
	defer f.Close()
	limit := fixed.MaxPackageBytes/3*4 + fixed.MaxResponseBytes
	body, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(body)) > limit {
		return demoEntry{}, ErrUnavailable
	}
	sp, pkg, err := ReadSignedFile(body)
	if err != nil {
		return demoEntry{}, err
	}
	m, err := ReadManifest(pkg)
	if err != nil {
		return demoEntry{}, err
	}
	if (sp.ListingID != "" && sp.ListingID != m.ID) || (sp.Version != "" && sp.Version != m.Version) {
		return demoEntry{}, ErrUnavailable
	}
	var extra struct {
		Author  string `json:"author"`
		Price   string `json:"price"`
		Network []struct {
			Host   string `json:"host"`
			Port   any    `json:"port"`
			Reason string `json:"reason"`
		} `json:"network"`
	}
	_ = json.Unmarshal(m.Raw, &extra)
	l := Listing{ID: m.ID, ModuleID: m.ID, Name: m.Name, Author: extra.Author, SigningKey: sp.KeyID, Version: m.Version,
		Permissions: m.Permissions, PriceNote: extra.Price,
		VersionHistory: []VersionEntry{{Version: m.Version, Permissions: m.Permissions}}}
	for _, n := range extra.Network {
		host := n.Host
		if port := fmt.Sprint(n.Port); n.Port != nil && port != "443" {
			host += ":" + port
		}
		l.Network = append(l.Network, strings.TrimSpace(host+": "+n.Reason))
	}
	sp.ListingID, sp.Version, sp.Digest = m.ID, m.Version, Digest(pkg)
	return demoEntry{listing: l, pkg: sp}, nil
}

func demoListings(query string) ([]Listing, error) {
	all, err := demoCatalog()
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(query))
	out := []Listing{}
	for _, e := range all {
		if q == "" || strings.Contains(strings.ToLower(e.listing.ID+" "+e.listing.Name+" "+e.listing.Author), q) {
			out = append(out, e.listing)
		}
	}
	return out, nil
}

func demoListing(id string) (Listing, SignedPackage, error) {
	all, err := demoCatalog()
	if err != nil {
		return Listing{}, SignedPackage{}, err
	}
	for _, e := range all {
		if e.listing.ID == id {
			return e.listing, e.pkg, nil
		}
	}
	return Listing{}, SignedPackage{}, ErrNotFound
}
