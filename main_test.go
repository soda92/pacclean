package main

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func TestParsePkgName(t *testing.T) {
	tests := []struct {
		file, name, ver, arch string
		ok                    bool
	}{
		{"linux-7.3.8.arch1-1-x86_64.pkg.tar.zst", "linux", "7.3.8.arch1-1", "x86_64", true},
		{"foo-bar-baz-1.2.3-4-any.pkg.tar.xz", "foo-bar-baz", "1.2.3-4", "any", true},
		{"1password-beta-8.11.18_34.BETA-34-x86_64.pkg.tar.zst", "1password-beta", "8.11.18_34.BETA-34", "x86_64", true},
		{"foo-1.0-1-x86_64.pkg.tar.zst.sig", "", "", "", false},
		{"random.txt", "", "", "", false},
	}
	for _, tc := range tests {
		got, ok := parsePkgName(tc.file)
		if ok != tc.ok {
			t.Fatalf("%s: ok=%v want %v", tc.file, ok, tc.ok)
		}
		if !ok {
			continue
		}
		if got.name != tc.name || got.version != tc.ver || got.arch != tc.arch {
			t.Errorf("%s: got %q %q %q", tc.file, got.name, got.version, got.arch)
		}
	}
}

// TestCompareVersions checks the pure-Go implementation against pacman's
// vercmp when it is available, plus a few fixed expectations.
func TestCompareVersions(t *testing.T) {
	pairs := [][2]string{
		{"1.0-1", "1.0-2"},
		{"1.0-2", "1.0-1"},
		{"1.0.1-1", "1.0-1"},
		{"1:1.0-1", "2.0-1"},
		{"2.0-1", "1:1.0-1"},
		{"1.0-1", "1.0-1"},
		{"1.0~rc1-1", "1.0-1"},
		{"1.0a-1", "1.0b-1"},
		{"1.0-1", "1.0a-1"},
		{"1.010-1", "1.10-1"},
		{"20240101-1", "20231231-1"},
		{"1.0rc1-1", "1.0-1"},
		{"1.0-1", "1.0a-1"},
		{"1.0.0-1", "1.0-1"},
		{"1.0-1", "1.0.0-1"},
		{"1.0_1-1", "1.0-1"},
		{"1.0-1", "1.0."},
		{"1.0.", "1.0-1"},
		{"1.0.1a-1", "1.0.1-1"},
	}

	vercmp, err := exec.LookPath("vercmp")
	for _, p := range pairs {
		got := sign(compareVersions(p[0], p[1]))
		if err == nil {
			out, err := exec.Command(vercmp, p[0], p[1]).Output()
			if err != nil {
				t.Fatalf("vercmp %q %q: %v", p[0], p[1], err)
			}
			want, err := strconv.Atoi(strings.TrimSpace(string(out)))
			if err != nil {
				t.Fatalf("vercmp output: %v", err)
			}
			if got != sign(want) {
				t.Errorf("compareVersions(%q,%q)=%d, vercmp=%d", p[0], p[1], got, want)
			}
		}
	}

	// Fixed expectations that hold regardless of vercmp being installed.
	if sign(compareVersions("1.0-1", "1.0-2")) != -1 {
		t.Error("1.0-1 should be older than 1.0-2")
	}
	if sign(compareVersions("1.0.1-1", "1.0-1")) != 1 {
		t.Error("1.0.1-1 should be newer than 1.0-1")
	}
	if sign(compareVersions("1:1.0-1", "2.0-1")) != 1 {
		t.Error("epoch 1 should beat 2.0")
	}
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	default:
		return 0
	}
}

func TestParseSize(t *testing.T) {
	tests := map[string]int64{
		"0":     0,
		"512":   512,
		"1K":    1 << 10,
		"20G":   20 << 30,
		"1GiB":  1 << 30,
		"1.5G":  3 << 29,
		"100MB": 100 * 1000 * 1000,
	}
	for in, want := range tests {
		got, err := parseSize(in)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if got != want {
			t.Errorf("%q: got %d want %d", in, got, want)
		}
	}
	if _, err := parseSize("nope"); err == nil {
		t.Error("expected error for invalid size")
	}
}
