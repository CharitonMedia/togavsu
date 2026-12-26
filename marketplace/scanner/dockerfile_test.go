package scanner

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

const (
	ubuntuBase  = "ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c"
	goSHAAmd64  = "174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91"
	goSHAArm64  = "6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb"
	selectStart = "RUN set -eu;"
)

// Each "RUN set -eu;" block in an image's Dockerfile opens with a per-architecture
// selection. The variables listed here are the ones that block must set.
var dockerfileSelections = []struct {
	file   string
	blocks [][]string
}{
	{"../Dockerfile", [][]string{{"go_sha"}}},
	{"../scanner.Dockerfile", [][]string{
		{"go_sha"},
		{"clam_sha", "fresh_sha"},
		{"trivy_arch", "crane_arch", "trivy_sha", "crane_sha"},
	}},
}

func TestDockerfileArchitectureSelection(t *testing.T) {
	sum := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, image := range dockerfileSelections {
		raw, err := os.ReadFile(image.file)
		if err != nil {
			t.Fatal(err)
		}
		blocks := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), selectStart)[1:]
		if len(blocks) != len(image.blocks) {
			t.Fatalf("%s: architecture blocks: %d", image.file, len(blocks))
		}
		for i, block := range blocks {
			end := strings.Index(block, "esac;")
			if end < 0 {
				t.Fatalf("%s: architecture selection missing", image.file)
			}
			// Execute the Dockerfile's actual selection code, before any download or
			// installation command. This exercises the legacy and BuildKit paths offline.
			script := "set -eu;" + strings.ReplaceAll(block[:end+len("esac;")], "\\\n", "")
			output := `printf '%s\n' "$TARGETARCH"`
			for _, name := range image.blocks[i] {
				output += ` "$` + name + `"`
			}
			for _, tc := range []struct {
				name, arch, want string
				set              bool
			}{
				{"legacy unset", "", "amd64", false}, {"legacy empty", "", "amd64", true},
				{"buildkit amd64", "amd64", "amd64", true}, {"buildkit arm64", "arm64", "arm64", true},
				{"unsupported", "s390x", "", true},
			} {
				t.Run(image.file+"/"+image.blocks[i][0]+"/"+tc.name, func(t *testing.T) {
					cmd := exec.Command("sh", "-c", script+output)
					for _, pair := range os.Environ() {
						if !strings.HasPrefix(pair, "TARGETARCH=") {
							cmd.Env = append(cmd.Env, pair)
						}
					}
					if tc.set {
						cmd.Env = append(cmd.Env, "TARGETARCH="+tc.arch)
					}
					out, err := cmd.CombinedOutput()
					if tc.want == "" {
						if err == nil || !regexp.MustCompile(`unsupported \w+ architecture: s390x`).Match(out) {
							t.Fatalf("unsupported: %s %v", out, err)
						}
						return
					}
					if err != nil {
						t.Fatalf("selection: %s %v", out, err)
					}
					fields := strings.Fields(string(out))
					if len(fields) != 1+len(image.blocks[i]) || fields[0] != tc.want {
						t.Fatalf("architecture: %s", out)
					}
					got := map[string]string{}
					for n, name := range image.blocks[i] {
						got[name] = fields[n+1]
						if strings.HasSuffix(name, "_sha") && !sum.MatchString(fields[n+1]) {
							t.Fatalf("missing checksum %s: %s", name, out)
						}
					}
					if value, ok := got["go_sha"]; ok {
						want := goSHAAmd64
						if tc.want == "arm64" {
							want = goSHAArm64
						}
						if value != want {
							t.Fatalf("Go tarball checksum: %s", value)
						}
					}
					if _, ok := got["trivy_arch"]; ok {
						trivy, crane := "64bit", "x86_64"
						if tc.want == "arm64" {
							trivy, crane = "ARM64", "arm64"
						}
						if got["trivy_arch"] != trivy || got["crane_arch"] != crane {
							t.Fatalf("tool architectures: %s", out)
						}
					}
				})
			}
		}
	}
}

// Both images build and run on the one pinned Ubuntu 26.04 base, with the official Go
// tarball in the build stage and current package updates in the shipped stage.
func TestDockerfilesUseUbuntuBase(t *testing.T) {
	for _, image := range dockerfileSelections {
		raw, err := os.ReadFile(image.file)
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		from := regexp.MustCompile(`(?m)^FROM\s+(\S+)(?:\s+AS\s+(\S+))?\s*$`).FindAllStringSubmatch(text, -1)
		if len(from) != 2 || from[0][2] != "build" || from[1][2] != "" {
			t.Fatalf("%s: stages: %v", image.file, from)
		}
		for _, stage := range from {
			if stage[1] != ubuntuBase {
				t.Fatalf("%s: base image %s", image.file, stage[1])
			}
		}
		if regexp.MustCompile(`(?i)debian:|bookworm|trixie|distroless|golang:`).MatchString(text) {
			t.Fatalf("%s names a Debian image", image.file)
		}
		last := strings.LastIndex(text, "\nFROM ")
		build, shipped := text[:last], text[last:]
		for _, want := range []string{"ARG GO_VERSION=1.27.5", "GOTOOLCHAIN=local", `https://go.dev/dl/go${GO_VERSION}.linux-${TARGETARCH}.tar.gz`, "sha256sum -c -"} {
			if !strings.Contains(build, want) {
				t.Fatalf("%s: build stage lacks %q", image.file, want)
			}
		}
		for _, want := range []string{"apt-get upgrade -y", "rm -f /usr/bin/pebble", "USER 65532:65532"} {
			if !strings.Contains(shipped, want) {
				t.Fatalf("%s: shipped stage lacks %q", image.file, want)
			}
		}
		for _, install := range regexp.MustCompile(`apt-get install[^;&\n]*`).FindAllString(text, -1) {
			if !strings.Contains(install, "--no-install-recommends") {
				t.Fatalf("%s: %q installs recommended packages", image.file, install)
			}
		}
		if strings.Contains(shipped, "/var/lib/dpkg") {
			t.Fatalf("%s: the shipped stage touches the package database", image.file)
		}
	}
}

func TestScannerDockerfilePinsClamAV(t *testing.T) {
	raw, err := os.ReadFile("../scanner.Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	version := regexp.MustCompile(`(?m)^ARG CLAMAV_VERSION=(\S+)\s*$`).FindStringSubmatch(text)
	if version == nil || !regexp.MustCompile(`^1\.(5\.([5-9]|[1-9][0-9])|[6-9]|[1-9][0-9])[0-9.]*\+dfsg-\d+ubuntu[0-9.]+$`).MatchString(version[1]) {
		t.Fatalf("ClamAV pin: %v", version)
	}
	for _, want := range []string{
		`apt-get download clamav="${CLAMAV_VERSION}" clamav-freshclam="${CLAMAV_VERSION}"`,
		`"clamav_${CLAMAV_VERSION}_${TARGETARCH}.deb"`,
		`"clamav-freshclam_${CLAMAV_VERSION}_${TARGETARCH}.deb" | sha256sum -c -`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("scanner image lacks %q", want)
		}
	}
}
