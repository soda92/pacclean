// pacclean prunes the pacman package cache.
//
// It keeps the newest N versions of every cached package, always preserves the
// currently installed version, and optionally prunes further when the cache
// exceeds a size limit or the filesystem runs low on free space.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "dev"

var pkgNameRE = regexp.MustCompile(`^(.+)-([^-]+)-([^-]+)-([^-]+)\.pkg\.tar\.(?:zst|xz|gz|bz2|lz4|lzo|Z)$`)

var errLocked = errors.New("another instance is already running")

type pkgFile struct {
	path    string
	name    string
	version string // version-release, e.g. "1.2.3-1"
	arch    string
	size    int64
	modTime time.Time
}

type pkgGroup struct {
	name  string
	files []pkgFile // sorted newest first
	size  int64
}

type options struct {
	cacheDir      string
	pacmanDB      string
	keep          int
	maxCacheSize  int64 // bytes, 0 disables
	minFreeBytes  int64 // bytes, 0 disables
	dryRun        bool
	rmUninstalled bool
	verbose       bool
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("pacclean: ")

	opts, showVersion, err := parseFlags()
	if err != nil {
		log.Fatal(err)
	}
	if showVersion {
		fmt.Println(version)
		return
	}
	if err := run(opts); err != nil {
		log.Fatal(err)
	}
}

func run(opts options) error {
	if opts.keep < 0 {
		return errors.New("--keep must be >= 0")
	}
	info, err := os.Stat(opts.cacheDir)
	if err != nil {
		return fmt.Errorf("cache dir: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("cache dir %s is not a directory", opts.cacheDir)
	}

	if !opts.dryRun {
		busy, err := pacmanTransactionRunning(opts.pacmanDB)
		if err != nil {
			return fmt.Errorf("pacman db: %w", err)
		}
		if busy {
			log.Print("pacman transaction in progress (db.lck present), skipping")
			return nil
		}
	}

	if !opts.dryRun {
		unlock, err := acquireLock(opts.cacheDir)
		if err != nil {
			if errors.Is(err, errLocked) {
				log.Print("another instance is running, skipping")
				return nil
			}
			return err
		}
		defer unlock()
	}

	scan, err := scanCache(opts.cacheDir)
	if err != nil {
		return err
	}
	if len(scan.files) == 0 && len(scan.orphanSigs) == 0 {
		log.Print("cache is empty")
		return nil
	}

	installed, err := loadInstalled()
	if err != nil {
		return err
	}

	groups := groupByPackage(scan.files)

	free, _, err := diskSpace(opts.cacheDir)
	if err != nil {
		return err
	}
	plan := buildPlan(groups, installed, opts, free)

	if len(plan.deletions) == 0 && len(scan.orphanSigs) == 0 {
		log.Printf("nothing to remove (cache %s, %d packages)", humanBytes(plan.total), len(scan.files))
		return nil
	}

	if opts.dryRun {
		log.Printf("dry-run: would remove %d package file(s) and %d orphaned signature(s), freeing %s (cache is %s)",
			countDeletions(groups, plan.deletions), len(scan.orphanSigs), humanBytes(plan.freed), humanBytes(plan.total))
		if opts.verbose {
			for _, p := range sortedPaths(plan.deletions) {
				log.Printf("would remove %s", filepath.Base(p))
			}
			for _, p := range scan.orphanSigs {
				log.Printf("would remove %s", filepath.Base(p))
			}
		}
		return nil
	}

	// A transaction may have started while we were planning; re-check before
	// touching the cache so we never race a live pacman run.
	if busy, err := pacmanTransactionRunning(opts.pacmanDB); err != nil {
		return fmt.Errorf("pacman db: %w", err)
	} else if busy {
		log.Print("pacman transaction started while planning, skipping deletion")
		return nil
	}

	var removed int
	var removedBytes int64
	for _, g := range groups {
		for _, f := range g.files {
			if !plan.deletions[f.path] {
				continue
			}
			if err := os.Remove(f.path); err != nil {
				log.Printf("failed to remove %s: %v", f.path, err)
				continue
			}
			// Signature files are optional; remove them alongside the package.
			if err := os.Remove(f.path + ".sig"); err != nil && !errors.Is(err, os.ErrNotExist) && opts.verbose {
				log.Printf("failed to remove %s.sig: %v", f.path, err)
			}
			removed++
			removedBytes += f.size
			if opts.verbose {
				log.Printf("removed %s", filepath.Base(f.path))
			}
		}
	}
	for _, p := range scan.orphanSigs {
		if err := os.Remove(p); err != nil {
			log.Printf("failed to remove %s: %v", p, err)
			continue
		}
		if opts.verbose {
			log.Printf("removed orphaned signature %s", filepath.Base(p))
		}
	}

	if !plan.goalMet {
		log.Print("warning: cache-size/free-space target not reached; kept the newest and installed versions")
	}
	log.Printf("removed %d package file(s), freed %s; cache is now %s",
		removed, humanBytes(removedBytes), humanBytes(plan.total-removedBytes))
	return nil
}

func parseFlags() (options, bool, error) {
	fs := flag.NewFlagSet("pacclean", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	var (
		cacheDir = fs.String("cache-dir", "/var/cache/pacman/pkg", "pacman package cache directory")
		pacmanDB = fs.String("pacman-db", "/var/lib/pacman", "pacman database directory (checked for db.lck)")
		keep     = fs.Int("keep", 2, "number of newest versions to keep per package")
		maxSize  = fs.String("max-cache-size", "0", "extra pruning when the cache exceeds this size (e.g. 20G); 0 disables")
		minFree  = fs.String("min-free", "", "extra pruning when free space drops below this (e.g. 10% or 5G)")
		dryRun   = fs.Bool("dry-run", false, "report what would be removed without deleting anything")
		rmUn     = fs.Bool("remove-uninstalled", false, "remove every cached version of packages that are not installed")
		verbose  = fs.Bool("verbose", false, "log every removed file")
		showVer  = fs.Bool("version", false, "print version and exit")
	)
	if err := fs.Parse(os.Args[1:]); err != nil {
		return options{}, false, err
	}
	if fs.NArg() > 0 {
		return options{}, false, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if *showVer {
		return options{}, true, nil
	}

	maxBytes, err := parseSize(*maxSize)
	if err != nil {
		return options{}, false, fmt.Errorf("--max-cache-size: %w", err)
	}

	var minBytes int64
	if v := strings.TrimSpace(*minFree); v != "" {
		if strings.HasSuffix(v, "%") {
			pct, err := strconv.ParseFloat(strings.TrimSuffix(v, "%"), 64)
			if err != nil || pct < 0 || pct > 100 {
				return options{}, false, fmt.Errorf("--min-free: invalid percentage %q", v)
			}
			_, total, err := diskSpace(*cacheDir)
			if err != nil {
				return options{}, false, fmt.Errorf("--min-free: %w", err)
			}
			minBytes = int64(float64(total) * pct / 100)
		} else {
			minBytes, err = parseSize(v)
			if err != nil {
				return options{}, false, fmt.Errorf("--min-free: %w", err)
			}
		}
	}

	return options{
		cacheDir:      *cacheDir,
		pacmanDB:      *pacmanDB,
		keep:          *keep,
		maxCacheSize:  maxBytes,
		minFreeBytes:  minBytes,
		dryRun:        *dryRun,
		rmUninstalled: *rmUn,
		verbose:       *verbose,
	}, false, nil
}

type cacheScan struct {
	files      []pkgFile
	orphanSigs []string // .sig files whose package file no longer exists
}

func scanCache(dir string) (cacheScan, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return cacheScan{}, err
	}
	var out cacheScan
	out.files = make([]pkgFile, 0, len(entries))
	existing := make(map[string]bool, len(entries))
	var sigs []string

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".sig") {
			// Only consider signatures of package files, never arbitrary .sig files.
			if _, ok := parsePkgName(strings.TrimSuffix(name, ".sig")); ok {
				sigs = append(sigs, filepath.Join(dir, name))
			}
			continue
		}
		pf, ok := parsePkgName(name)
		if !ok {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		pf.path = filepath.Join(dir, name)
		pf.size = info.Size()
		pf.modTime = info.ModTime()
		existing[name] = true
		out.files = append(out.files, pf)
	}

	for _, s := range sigs {
		pkg := strings.TrimSuffix(filepath.Base(s), ".sig")
		if !existing[pkg] {
			out.orphanSigs = append(out.orphanSigs, s)
		}
	}
	return out, nil
}

func parsePkgName(filename string) (pkgFile, bool) {
	m := pkgNameRE.FindStringSubmatch(filename)
	if m == nil {
		return pkgFile{}, false
	}
	return pkgFile{
		name:    m[1],
		version: m[2] + "-" + m[3],
		arch:    m[4],
	}, true
}

func groupByPackage(files []pkgFile) []pkgGroup {
	byName := make(map[string]*pkgGroup)
	for _, f := range files {
		g, ok := byName[f.name]
		if !ok {
			g = &pkgGroup{name: f.name}
			byName[f.name] = g
		}
		g.files = append(g.files, f)
		g.size += f.size
	}
	groups := make([]pkgGroup, 0, len(byName))
	for _, g := range byName {
		sort.SliceStable(g.files, func(i, j int) bool {
			return compareVersions(g.files[i].version, g.files[j].version) > 0
		})
		groups = append(groups, *g)
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].name < groups[j].name })
	return groups
}

type cleanupPlan struct {
	deletions map[string]bool
	total     int64
	freed     int64
	goalMet   bool
}

// buildPlan decides which files to delete. It is pure so it can be unit
// tested: groups must already be sorted newest first.
func buildPlan(groups []pkgGroup, installed map[string]string, opts options, free int64) cleanupPlan {
	p := cleanupPlan{deletions: make(map[string]bool)}
	for _, g := range groups {
		p.total += g.size
	}

	for _, g := range groups {
		inst := installed[g.name]
		for i, f := range g.files {
			keep := i < opts.keep
			if inst != "" && f.version == inst {
				keep = true // never delete the version that is actually installed
			}
			if opts.rmUninstalled && inst == "" {
				keep = false
			}
			if !keep {
				p.deletions[f.path] = true
			}
		}
	}
	p.freed = sumSizes(groups, p.deletions)

	if opts.maxCacheSize == 0 && opts.minFreeBytes == 0 {
		p.goalMet = true
		return p
	}

	// Second pass: honour a hard cache-size cap and/or a free-space floor.
	// This may delete extra kept versions, but never the newest one or the
	// currently installed one.
	var cands []pkgFile
	for _, g := range groups {
		inst := installed[g.name]
		for i, f := range g.files {
			if p.deletions[f.path] || i == 0 {
				continue
			}
			if inst != "" && f.version == inst {
				continue
			}
			cands = append(cands, f)
		}
	}
	// Oldest first: prefer dropping the least recently downloaded copy.
	sort.Slice(cands, func(i, j int) bool {
		return cands[i].modTime.Before(cands[j].modTime)
	})

	current := p.total - p.freed
	var extra int64
	for _, f := range cands {
		sizeOK := opts.maxCacheSize == 0 || current-extra <= opts.maxCacheSize
		freeOK := opts.minFreeBytes == 0 || free+extra >= opts.minFreeBytes
		if sizeOK && freeOK {
			break
		}
		p.deletions[f.path] = true
		extra += f.size
	}
	p.freed += extra
	p.goalMet = (opts.maxCacheSize == 0 || current-extra <= opts.maxCacheSize) &&
		(opts.minFreeBytes == 0 || free+extra >= opts.minFreeBytes)
	return p
}

// pacmanTransactionRunning reports whether pacman holds its database lock.
// This is a best-effort guard against pruning the cache during a real
// transaction; pacman creates and removes db.lck around each transaction.
func pacmanTransactionRunning(dbDir string) (bool, error) {
	_, err := os.Stat(filepath.Join(dbDir, "db.lck"))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func loadInstalled() (map[string]string, error) {
	out, err := exec.Command("pacman", "-Q").Output()
	if err != nil {
		return nil, fmt.Errorf("pacman -Q: %w", err)
	}
	installed := make(map[string]string)
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		v := fields[1]
		if i := strings.IndexByte(v, ':'); i >= 0 {
			v = v[i+1:] // drop epoch, cache filenames do not carry it
		}
		installed[fields[0]] = v
	}
	return installed, sc.Err()
}

func sumSizes(groups []pkgGroup, deletions map[string]bool) int64 {
	var n int64
	for _, g := range groups {
		for _, f := range g.files {
			if deletions[f.path] {
				n += f.size
			}
		}
	}
	return n
}

func countDeletions(groups []pkgGroup, deletions map[string]bool) int {
	n := 0
	for _, g := range groups {
		for _, f := range g.files {
			if deletions[f.path] {
				n++
			}
		}
	}
	return n
}

func sortedPaths(deletions map[string]bool) []string {
	paths := make([]string, 0, len(deletions))
	for p := range deletions {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths
}

func acquireLock(dir string) (func(), error) {
	path := filepath.Join(dir, ".pacclean.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errLocked
		}
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func diskSpace(dir string) (free, total int64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	bsize := int64(st.Bsize)
	return int64(st.Bavail) * bsize, int64(st.Blocks) * bsize, nil
}

// parseSize accepts plain bytes or K/M/G/T suffixes, with optional iB/B
// (e.g. 512M, 20G, 1GiB, 1000000).
func parseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" {
		return 0, nil
	}
	upper := strings.ToUpper(s)
	units := []struct {
		suffix string
		mult   int64
	}{
		{"KIB", 1 << 10}, {"MIB", 1 << 20}, {"GIB", 1 << 30}, {"TIB", 1 << 40},
		{"KB", 1000}, {"MB", 1000 * 1000}, {"GB", 1000 * 1000 * 1000}, {"TB", 1000 * 1000 * 1000 * 1000},
		{"K", 1 << 10}, {"M", 1 << 20}, {"G", 1 << 30}, {"T", 1 << 40},
		{"B", 1},
	}
	mult := int64(1)
	for _, u := range units {
		if strings.HasSuffix(upper, u.suffix) {
			mult = u.mult
			upper = strings.TrimSpace(strings.TrimSuffix(upper, u.suffix))
			break
		}
	}
	n, err := strconv.ParseFloat(upper, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	if n < 0 {
		return 0, fmt.Errorf("size must not be negative: %q", s)
	}
	return int64(n * float64(mult)), nil
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// --- pacman version comparison (same algorithm as libalpm's vercmp) ---

func compareVersions(a, b string) int {
	ae, av, ar := splitEVR(a)
	be, bv, br := splitEVR(b)
	if r := rpmvercmp(ae, be); r != 0 {
		return r
	}
	if r := rpmvercmp(av, bv); r != 0 {
		return r
	}
	if ar != "" && br != "" {
		return rpmvercmp(ar, br)
	}
	return 0
}

func splitEVR(s string) (epoch, ver, rel string) {
	epoch = "0"
	if i := strings.IndexByte(s, ':'); i >= 0 {
		epoch = s[:i]
		s = s[i+1:]
	}
	if i := strings.LastIndexByte(s, '-'); i >= 0 {
		return epoch, s[:i], s[i+1:]
	}
	return epoch, s, ""
}

// rpmvercmp mirrors libalpm's rpmvercmp() from version.c.
func rpmvercmp(a, b string) int {
	if a == b {
		return 0
	}
	i, j := 0, 0   // current position
	pi, pj := 0, 0 // end of the previously compared segment

	for i < len(a) && j < len(b) {
		for i < len(a) && !isAlnum(a[i]) {
			i++
		}
		for j < len(b) && !isAlnum(b[j]) {
			j++
		}
		if i >= len(a) || j >= len(b) {
			break
		}

		// If the separator lengths differ, the side with more separators wins.
		if i-pi != j-pj {
			if i-pi < j-pj {
				return -1
			}
			return 1
		}

		startA, startB := i, j
		isnum := isDigit(a[i])
		if isnum {
			for i < len(a) && isDigit(a[i]) {
				i++
			}
			for j < len(b) && isDigit(b[j]) {
				j++
			}
		} else {
			for i < len(a) && isAlpha(a[i]) {
				i++
			}
			for j < len(b) && isAlpha(b[j]) {
				j++
			}
		}

		segA, segB := a[startA:i], b[startB:j]
		if segA == "" {
			return -1 // cannot happen
		}
		// Numeric segments always beat alpha (empty) segments.
		if segB == "" {
			if isnum {
				return 1
			}
			return -1
		}
		if isnum {
			// Compare as numbers: strip leading zeros, then length, then text.
			segA = strings.TrimLeft(segA, "0")
			segB = strings.TrimLeft(segB, "0")
			if len(segA) != len(segB) {
				if len(segA) > len(segB) {
					return 1
				}
				return -1
			}
		}
		if segA != segB {
			if segA > segB {
				return 1
			}
			return -1
		}

		pi, pj = i, j
	}

	aEmpty, bEmpty := i >= len(a), j >= len(b)
	if aEmpty && bEmpty {
		return 0
	}
	// A remaining alpha suffix never beats an empty string.
	if (aEmpty && !isAlpha(b[j])) || (!aEmpty && isAlpha(a[i])) {
		return -1
	}
	return 1
}

func isAlnum(c byte) bool { return isDigit(c) || isAlpha(c) }
func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isAlpha(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
