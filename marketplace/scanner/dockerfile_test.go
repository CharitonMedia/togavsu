package scanner

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func TestDockerfileArchitectureSelection(t *testing.T) {
	raw, err := os.ReadFile("../scanner.Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	blocks := strings.Split(string(raw), "RUN set -eu;")[1:]
	if len(blocks) != 2 {
		t.Fatalf("architecture blocks: %d", len(blocks))
	}
	for i, block := range blocks {
		end := strings.Index(block, "esac;")
		if end < 0 {
			t.Fatal("architecture selection missing")
		}
		// Execute the Dockerfile's actual selection code, before any download or
		// installation command. This exercises the legacy and BuildKit paths offline.
		script := "set -eu;" + strings.ReplaceAll(block[:end+len("esac;")], "\\\n", "")
		output := `printf '%s\n' "$TARGETARCH" "$clam_sha" "$fresh_sha"`
		if i == 1 {
			output = `printf '%s\n' "$TARGETARCH" "$trivy_arch" "$crane_arch" "$trivy_sha" "$crane_sha"`
		}
		for _, tc := range []struct {
			name, arch, want string
			set              bool
		}{
			{"legacy unset", "", "amd64", false}, {"legacy empty", "", "amd64", true},
			{"buildkit amd64", "amd64", "amd64", true}, {"buildkit arm64", "arm64", "arm64", true},
			{"unsupported", "s390x", "", true},
		} {
			t.Run(string(rune('0'+i))+"/"+tc.name, func(t *testing.T) {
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
					if err == nil || !strings.Contains(string(out), "unsupported scanner architecture: s390x") {
						t.Fatalf("unsupported: %s %v", out, err)
					}
					return
				}
				if err != nil {
					t.Fatalf("selection: %s %v", out, err)
				}
				fields := strings.Fields(string(out))
				wantCount := 3
				if i == 1 {
					wantCount = 5
				}
				if len(fields) != wantCount || fields[0] != tc.want {
					t.Fatalf("architecture: %s", out)
				}
				for _, sum := range fields[len(fields)-2:] {
					if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(sum) {
						t.Fatalf("missing checksum: %s", out)
					}
				}
				if i == 1 {
					trivy, crane := "64bit", "x86_64"
					if tc.want == "arm64" {
						trivy, crane = "ARM64", "arm64"
					}
					if fields[1] != trivy || fields[2] != crane {
						t.Fatalf("tool architectures: %s", out)
					}
				}
			})
		}
	}
}
