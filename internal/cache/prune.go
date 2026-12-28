package cache

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
)

const (
	gib = int64(1) << 30

	// CASName is the only compilation cache in the cas folder.
	CASName = "compilation-cache"

	scanInterval     = 6 * time.Hour // periodic scan when disk pressure does not trigger one sooner
	pressureInterval = 15 * time.Minute
	pressureFloor    = 5 * gib
	recentUse        = 2 * time.Hour  // an app or debugger can still use a build that ended just now
	orphanIdle       = 24 * time.Hour // a deleted worktree can come back, for example when somebody creates it again
	staleNew         = time.Hour      // a new-* folder lives for milliseconds, so an old one is from a killed process
	keepLogs         = 20
	maxListed        = 50
)

// PruneOptions are the limits of one cleanup.
type PruneOptions struct {
	Limits config.Limits
	DryRun bool
	// Force measures all folders even when the last scan was a short time ago.
	Force bool
	// Wait is how long to wait for another cleanup. 0: that one is enough, return an empty report.
	// More: somebody asked for this cleanup, so the error is busy when it cannot start.
	Wait time.Duration
	// Free returns the free bytes of the volume that holds the cache. Default DiskFree.
	Free func(path string) int64
	Now  time.Time
}

// candidate is a folder that may be deleted.
type candidate struct {
	unit
	isOrphan bool
}

type decision struct {
	candidate
	reason string // idle, orphaned, low_disk or over_size
}

// plan decides what to delete and never touches the disk. First every folder that was idle for too
// long, then the least recently used ones until the limits are met. Folders of deleted worktrees
// go first and after a shorter idle time, because nobody can use them again. Without a limit for the
// idle time, no folder goes because of its age.
func plan(all []candidate, free, total, minFree, maxTotal int64, maxIdle time.Duration, now time.Time) []decision {
	order := slices.Clone(all)
	slices.SortFunc(order, func(a, b candidate) int {
		if a.isOrphan != b.isOrphan {
			if a.isOrphan {
				return -1
			}
			return 1
		}
		return cmp.Or(a.lastUsed.Compare(b.lastUsed), strings.Compare(a.path, b.path))
	})
	var out []decision
	var rest []candidate
	for _, c := range order {
		idle := now.Sub(c.lastUsed)
		switch {
		case maxIdle > 0 && idle > maxIdle:
			out = append(out, decision{c, "idle"})
		case maxIdle > 0 && c.isOrphan && idle > orphanIdle:
			out = append(out, decision{c, "orphaned"})
		default:
			rest = append(rest, c)
			continue
		}
		free, total = free+c.bytes, total-c.bytes
	}
	for _, c := range rest {
		switch {
		case minFree > 0 && free < minFree:
			out = append(out, decision{c, "low_disk"})
		case maxTotal > 0 && total > maxTotal:
			out = append(out, decision{c, "over_size"})
		default:
			return out
		}
		free, total = free+c.bytes, total-c.bytes
	}
	return out
}

type pruner struct {
	*Store
	opts PruneOptions
	rep  *model.CleanReport
}

// Prune deletes old cache folders. Only one prune runs at a time, see PruneOptions.Wait.
func (s *Store) Prune(opts PruneOptions) (*model.CleanReport, error) {
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	if opts.Free == nil {
		opts.Free = DiskFree
	}
	p := &pruner{s, opts, &model.CleanReport{
		Root:      s.Root,
		DryRun:    opts.DryRun,
		Actions:   []model.CleanAction{},
		Skipped:   []model.CleanSkip{},
		FreeBytes: opts.Free(s.Root),
	}}
	root := s.Root
	if s.xcodeRoot != "" {
		root = s.xcodeRoot
	}
	if _, err := os.Stat(root); err != nil {
		return p.rep, nil // nothing was built yet
	}
	if !opts.DryRun {
		lock, err := s.LockMachine("prune", "the cache cleanup", opts.Wait)
		if err != nil {
			var e *model.Error
			if opts.Wait == 0 && errors.As(err, &e) && e.Code == model.CodeBusy {
				p.rep.Warnings = append(p.rep.Warnings, e.Message)
				return p.rep, nil
			}
			return nil, err
		}
		defer lock.Release()
	}
	p.run()
	p.rep.Actions, p.rep.ActionsOmitted = model.Cap(p.rep.Actions, maxListed)
	p.rep.Skipped, p.rep.SkippedOmitted = model.Cap(p.rep.Skipped, maxListed)
	return p.rep, nil
}

func (s *Store) pruneStamp() string { return filepath.Join(s.Root, string(locks), "last-prune") }

type pruneStampData struct {
	Version int   `json:"version"`
	Free    int64 `json:"free"`
	Total   int64 `json:"total"`
}

// PruneDue checks the scan time and disk pressure without measuring cache folders.
func (s *Store) PruneDue(opts PruneOptions) bool {
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	if opts.Free == nil {
		opts.Free = DiskFree
	}
	path := s.pruneStamp()
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		info, err := os.Lstat(path)
		return err != nil || opts.Now.Sub(info.ModTime()) >= scanInterval
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return true
	}
	age := opts.Now.Sub(info.ModTime())
	if age >= scanInterval {
		return true
	}
	if age < pressureInterval || opts.Limits.MaxTotalGB <= 0 || !info.Mode().IsRegular() {
		return false
	}
	const maxStampBytes = 1024
	data, err := io.ReadAll(io.LimitReader(f, maxStampBytes+1))
	// Zero is valid for both fields. Missing fields mean the stamp is damaged.
	stamp := pruneStampData{Free: -1, Total: -1}
	if err != nil || len(data) > maxStampBytes || json.Unmarshal(data, &stamp) != nil {
		return false
	}
	if stamp.Version != 1 || stamp.Free < 0 || stamp.Total < 0 {
		return false
	}
	room := max(pressureFloor, int64(opts.Limits.MaxTotalGB)*gib-stamp.Total)
	free := opts.Free(s.Root)
	return free >= 0 && stamp.Free-free > room
}

// LowDisk says if the disk has less free space than the limit. It is cheap.
func (s *Store) LowDisk(opts PruneOptions) bool {
	if opts.Free == nil {
		opts.Free = DiskFree
	}
	return opts.Limits.MinFreeGB > 0 && opts.Free(s.Root) < int64(opts.Limits.MinFreeGB)*gib
}

func (p *pruner) run() {
	lim, now := p.opts.Limits, p.opts.Now
	maxIdle := time.Duration(lim.MaxIdleDays) * 24 * time.Hour
	minFree := int64(lim.MinFreeGB) * gib

	for _, u := range p.list(trash) {
		if strings.HasPrefix(u.name, newPrefix) && now.Sub(u.lastUsed) < staleNew {
			continue
		}
		p.remove(u, "leftover")
	}

	if !p.opts.Force && !p.opts.DryRun && p.rep.FreeBytes >= minFree && !p.PruneDue(p.opts) {
		return
	}

	dds, ddBytes := p.candidates(DerivedData)
	p.rep.TotalBytes = ddBytes
	before := p.rep.FreedBytes
	for _, d := range plan(dds, p.rep.FreeBytes, ddBytes, minFree, int64(lim.MaxTotalGB)*gib, maxIdle, now) {
		p.remove(d.unit, d.reason)
	}
	ddBytes -= p.rep.FreedBytes - before

	p.pruneLogs(maxIdle)

	tools, toolBytes := p.candidates(HostTools)
	p.rep.HostToolsBytes = toolBytes
	for _, d := range plan(tools, p.rep.FreeBytes, toolBytes, minFree, int64(lim.HostToolsMaxGB)*gib, maxIdle, now) {
		p.remove(d.unit, d.reason)
	}

	// The compilation cache goes last: it makes every next build fast.
	for _, u := range p.list(CAS) {
		u.bytes = diskUsage(u.path)
		p.rep.CASBytes += u.bytes
		if !u.owned {
			p.skip(u.path, refuseNotOwned, 0)
		} else if minFree > 0 && p.rep.FreeBytes < minFree {
			p.remove(u, "low_disk")
		} else if lim.CASMaxGB > 0 && u.bytes > int64(lim.CASMaxGB)*gib {
			p.remove(u, "over_size")
		}
	}

	if minFree > 0 && p.rep.FreeBytes < minFree {
		p.rep.Warnings = append(p.rep.Warnings, fmt.Sprintf("low disk space: %d GB free on the volume of %s, min_free_gb is %d", p.rep.FreeBytes/gib, p.Root, lim.MinFreeGB))
	}
	if !p.opts.DryRun {
		writePruneStamp(p.pruneStamp(), now, pruneStampData{Version: 1, Free: p.opts.Free(p.Root), Total: ddBytes})
	}
}

// writePruneStamp never follows a symlink, even if another process replaces the path.
func writePruneStamp(path string, now time.Time, data pruneStampData) {
	fd, err := unix.Open(path, unix.O_CREAT|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_WRONLY|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) == nil && st.Mode&unix.S_IFMT == unix.S_IFREG && st.Nlink == 1 {
		content, err := json.Marshal(data)
		if err != nil || unix.Ftruncate(fd, 0) != nil {
			return
		}
		if n, err := unix.Write(fd, content); err != nil || n != len(content) {
			return
		}
		tv := unix.NsecToTimeval(now.UnixNano())
		_ = unix.Futimes(fd, []unix.Timeval{tv, tv})
	}
}

// candidates measures all folders of one kind and returns the ones that may be deleted.
func (p *pruner) candidates(k Kind) (out []candidate, total int64) {
	for _, u := range p.list(k) {
		u.bytes = diskUsage(u.path)
		total += u.bytes
		c := candidate{u, u.orphaned()}
		switch locked, pid := p.probeUnit(k, u.name); {
		case p.userPaths[k] != "":
			p.skip(u.path, refuseUserPath, 0)
		case !u.owned:
			p.skip(u.path, refuseNotOwned, 0)
		case locked:
			p.skip(u.path, refuseLocked, pid)
		case !c.isOrphan && p.opts.Now.Sub(u.lastUsed) < recentUse:
			p.skip(u.path, "recently_used", 0)
		default:
			out = append(out, c)
		}
	}
	return out, total
}

func (p *pruner) pruneLogs(maxIdle time.Duration) {
	for _, u := range p.list(Logs) {
		if !u.owned {
			p.skip(u.path, refuseNotOwned, 0)
			continue
		}
		if maxIdle > 0 && p.opts.Now.Sub(u.lastUsed) > maxIdle {
			u.bytes = diskUsage(u.path)
			p.remove(u, "idle")
			continue
		}
		entries, _ := os.ReadDir(u.path)
		var infos []os.FileInfo
		for _, e := range entries {
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() && strings.HasSuffix(e.Name(), ".log") {
				infos = append(infos, info)
			}
		}
		slices.SortFunc(infos, func(a, b os.FileInfo) int {
			return cmp.Or(b.ModTime().Compare(a.ModTime()), strings.Compare(b.Name(), a.Name()))
		})
		for _, info := range infos[min(keepLogs, len(infos)):] {
			p.delete(u, &logFile{filepath.Join(u.path, info.Name()), idOf(info)}, info.Size(), info.ModTime(), "old_log")
		}
	}
}

func (p *pruner) remove(u unit, reason string) {
	p.delete(u, nil, u.bytes, u.lastUsed, reason)
}

// delete removes one thing, or only reports it in a dry run.
func (p *pruner) delete(u unit, file *logFile, bytes int64, lastUsed time.Time, reason string) {
	path := u.path
	if file != nil {
		path = file.path
	}
	if p.opts.DryRun {
		if !u.owned {
			p.skip(path, refuseNotOwned, 0)
			return
		}
		if locked, pid := p.probeUnit(u.kind, u.name); locked {
			p.skip(path, refuseLocked, pid)
			return
		}
	} else {
		if err := p.Store.remove(u, file); err != nil {
			var r refusal
			if !errors.As(err, &r) {
				r = refusal(err.Error())
			} else if err != error(r) { // the folder could not go back to its place
				p.rep.Warnings = append(p.rep.Warnings, err.Error())
			}
			p.skip(path, r, 0)
			return
		}
	}
	p.rep.Actions = append(p.rep.Actions, model.CleanAction{
		Path: path, Bytes: bytes, IdleDays: days(p.opts.Now, lastUsed), Reason: reason, Removed: !p.opts.DryRun,
	})
	p.rep.FreedBytes += bytes
	p.rep.FreeBytes += bytes
}

func (p *pruner) skip(path string, reason refusal, pid int) {
	p.rep.Skipped = append(p.rep.Skipped, model.CleanSkip{Path: path, Reason: string(reason), HolderPID: pid})
}

func days(now, then time.Time) int64 { return max(0, int64(now.Sub(then).Hours()/24)) }

// Status measures every cache folder.
func (s *Store) Status(now time.Time) *model.CacheStatusReport {
	entry := func(u unit) model.CacheEntry {
		locked, _ := s.probeUnit(u.kind, u.name)
		return model.CacheEntry{
			Name: u.name, Path: u.path, Bytes: diskUsage(u.path), IdleDays: days(now, u.lastUsed),
			Owned: u.owned, Locked: locked, Worktree: u.worktree, Orphaned: u.orphaned(),
		}
	}
	rep := &model.CacheStatusReport{
		Root:        s.Root,
		FreeBytes:   DiskFree(s.Root),
		DerivedData: []model.CacheEntry{},
		HostTools:   []model.CacheEntry{},
		CAS:         model.CacheEntry{Name: CASName, Path: s.Path(CAS, CASName)},
		LogsBytes:   diskUsage(s.base(Logs)),
	}
	for _, u := range s.list(DerivedData) {
		e := entry(u)
		rep.TotalDerivedBytes += e.Bytes
		rep.DerivedData = append(rep.DerivedData, e)
	}
	for _, u := range s.list(HostTools) {
		rep.HostTools = append(rep.HostTools, entry(u))
	}
	for _, u := range s.list(CAS) {
		if u.path == rep.CAS.Path {
			rep.CAS = entry(u)
		}
	}
	rep.DerivedData, rep.DerivedDataOmitted = model.Cap(rep.DerivedData, maxListed)
	rep.HostTools, rep.HostToolsOmitted = model.Cap(rep.HostTools, maxListed)
	return rep
}
