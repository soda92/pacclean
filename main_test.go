package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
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

func mkFile(name, ver string, size, mtime int64) pkgFile {
	return pkgFile{
		path:    filepath.Join("/cache", name+"-"+ver+"-x86_64.pkg.tar.zst"),
		name:    name,
		version: ver,
		size:    size,
		modTime: time.Unix(mtime, 0),
	}
}

func oneGroup(files ...pkgFile) []pkgGroup {
	g := pkgGroup{name: files[0].name, files: files}
	for _, f := range files {
		g.size += f.size
	}
	return []pkgGroup{g}
}

func deletedBases(p cleanupPlan) []string {
	var out []string
	for path := range p.deletions {
		out = append(out, filepath.Base(path))
	}
	sort.Strings(out)
	return out
}

func TestBuildPlan(t *testing.T) {
	three := func() []pkgGroup {
		return oneGroup(
			mkFile("foo", "3.0-1", 300, 3),
			mkFile("foo", "2.0-1", 200, 2),
			mkFile("foo", "1.0-1", 100, 1),
		)
	}

	tests := []struct {
		name    string
		groups  []pkgGroup
		inst    map[string]string
		opts    options
		free    int64
		want    []string
		goalMet bool
	}{
		{
			name:    "keep two newest",
			groups:  three(),
			opts:    options{keep: 2},
			want:    []string{"foo-1.0-1-x86_64.pkg.tar.zst"},
			goalMet: true,
		},
		{
			name:    "installed old version is preserved",
			groups:  three(),
			inst:    map[string]string{"foo": "1.0-1"},
			opts:    options{keep: 1},
			want:    []string{"foo-2.0-1-x86_64.pkg.tar.zst"},
			goalMet: true,
		},
		{
			name:   "remove-uninstalled deletes every version",
			groups: three(),
			opts:   options{keep: 2, rmUninstalled: true},
			want: []string{
				"foo-1.0-1-x86_64.pkg.tar.zst",
				"foo-2.0-1-x86_64.pkg.tar.zst",
				"foo-3.0-1-x86_64.pkg.tar.zst",
			},
			goalMet: true,
		},
		{
			name:   "cache-size cap prunes the kept version",
			groups: three(),
			opts:   options{keep: 2, maxCacheSize: 300},
			want: []string{
				"foo-1.0-1-x86_64.pkg.tar.zst",
				"foo-2.0-1-x86_64.pkg.tar.zst",
			},
			goalMet: true,
		},
		{
			name:   "free-space floor never deletes the newest",
			groups: three(),
			opts:   options{keep: 2, minFreeBytes: 1000},
			want: []string{
				"foo-1.0-1-x86_64.pkg.tar.zst",
				"foo-2.0-1-x86_64.pkg.tar.zst",
			},
			goalMet: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := buildPlan(tc.groups, tc.inst, tc.opts, tc.free)
			got := deletedBases(p)
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("deleted %v, want %v", got, tc.want)
			}
			if p.goalMet != tc.goalMet {
				t.Errorf("goalMet=%v, want %v", p.goalMet, tc.goalMet)
			}
		})
	}
}

func TestPacmanTransactionRunning(t *testing.T) {
	dir := t.TempDir()
	busy, err := pacmanTransactionRunning(dir)
	if err != nil {
		t.Fatal(err)
	}
	if busy {
		t.Error("expected no transaction in an empty directory")
	}
	if err := os.WriteFile(filepath.Join(dir, "db.lck"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	busy, err = pacmanTransactionRunning(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !busy {
		t.Error("expected a transaction when db.lck exists")
	}
}

func TestScanCacheOrphanSigs(t *testing.T) {
	dir := t.TempDir()
	write := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("foo-1.0-1-x86_64.pkg.tar.zst")
	write("foo-1.0-1-x86_64.pkg.tar.zst.sig")
	write("bar-2.0-1-x86_64.pkg.tar.zst.sig")
	write("notes.txt")
	write("notes.txt.sig")

	scan, err := scanCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.files) != 1 {
		t.Errorf("files=%d, want 1", len(scan.files))
	}
	if len(scan.orphanSigs) != 1 || filepath.Base(scan.orphanSigs[0]) != "bar-2.0-1-x86_64.pkg.tar.zst.sig" {
		t.Errorf("orphan sigs=%v", scan.orphanSigs)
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
