package cache

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MikeChongCan/super-build/internal/config"
)

func TestPruneDiskPressure(t *testing.T) {
	for _, tc := range []struct {
		name       string
		age        time.Duration
		freeChange int64
		limit      int
		stamp      string
		wantScan   bool
	}{
		{"right after scan", 0, -20 * gib, 10, "", false},
		{"lost room", 15 * time.Minute, -11 * gib, 10, "", true},
		{"before fifteen minutes", 15*time.Minute - time.Second, -11 * gib, 10, "", false},
		{"floor not exceeded", 15 * time.Minute, -5 * gib, 1, "", false},
		{"floor exceeded", 15 * time.Minute, -5*gib - 1, 1, "", true},
		{"no limit", 15 * time.Minute, -20 * gib, 0, "", false},
		{"increased limit", 15 * time.Minute, -11 * gib, 20, "", false},
		{"free grew", 15 * time.Minute, 20 * gib, 10, "", false},
		{"old empty stamp", 15 * time.Minute, -20 * gib, 10, "empty", false},
		{"damaged stamp", 15 * time.Minute, -20 * gib, 10, "damaged", false},
		{"incomplete stamp", 15 * time.Minute, -20 * gib, 10, "incomplete", false},
		{"oversized stamp", 15 * time.Minute, -20 * gib, 10, "oversized", false},
		{"old empty stamp six hours", 6 * time.Hour, 0, 10, "empty", true},
		{"damaged stamp six hours", 6 * time.Hour, 0, 10, "damaged", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t, nil)
			makeUnit(t, s, DerivedData, "a", "", 0)
			start := time.Now().Truncate(time.Second)
			free := 100 * gib
			opts := PruneOptions{Now: start, Limits: config.Limits{MaxTotalGB: 10}, Free: func(string) int64 { return free }}
			if _, err := s.Prune(opts); err != nil {
				t.Fatal(err)
			}
			if tc.stamp != "" {
				content := ""
				if tc.stamp == "damaged" {
					content = "broken"
				}
				if tc.stamp == "incomplete" {
					content = `{"version":1,"free":107374182400}`
				}
				if tc.stamp == "oversized" {
					content = `{"version":1,"free":107374182400,"total":0}` + strings.Repeat(" ", 1024)
				}
				if err := os.WriteFile(s.pruneStamp(), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(s.pruneStamp(), start, start); err != nil {
					t.Fatal(err)
				}
			}
			free += tc.freeChange
			opts.Now = start.Add(tc.age)
			opts.Limits.MaxTotalGB = tc.limit
			if got := s.PruneDue(opts); got != tc.wantScan {
				t.Errorf("due = %v, want %v", got, tc.wantScan)
			}
			if _, err := s.Prune(opts); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(s.pruneStamp())
			if err != nil {
				t.Fatal(err)
			}
			if got := info.ModTime().After(start); got != tc.wantScan {
				t.Errorf("scanned = %v, want %v", got, tc.wantScan)
			}
		})
	}
}

func TestPruneStampRecordsEndOfScan(t *testing.T) {
	s := newStore(t, nil)
	old := makeUnit(t, s, DerivedData, "old", "", 30*24*time.Hour)
	kept := makeUnit(t, s, DerivedData, "kept", "", 0)
	freeCalls := 0
	opts := PruneOptions{Now: time.Now(), Limits: config.Limits{MaxIdleDays: 14, MaxTotalGB: 10}, Free: func(string) int64 {
		freeCalls++
		return int64(100+freeCalls) * gib
	}}
	if _, err := s.Prune(opts); err != nil {
		t.Fatal(err)
	}
	if exists(old.path) {
		t.Fatal("old folder was not removed")
	}
	data, err := os.ReadFile(s.pruneStamp())
	if err != nil {
		t.Fatal(err)
	}
	var stamp pruneStampData
	if err := json.Unmarshal(data, &stamp); err != nil {
		t.Fatal(err)
	}
	if stamp.Total != diskUsage(kept.path) || stamp.Free != 102*gib || freeCalls != 2 {
		t.Errorf("stamp = %+v, calls = %d, retained bytes = %d", stamp, freeCalls, diskUsage(kept.path))
	}
}

func TestPruneDueUsesCurrentLimitAndMeasuredTotal(t *testing.T) {
	s := newStore(t, nil)
	start := time.Now().Truncate(time.Second)
	write(t, s.pruneStamp(), `{"version":1,"free":107374182400,"total":21474836480}`)
	if err := os.Chtimes(s.pruneStamp(), start, start); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		limit int
		lost  int64
		due   bool
	}{
		{"equal to room", 30, 10 * gib, false},
		{"above room", 30, 10*gib + 1, true},
		{"larger current limit", 40, 11 * gib, false},
		{"lower current limit uses floor", 15, 5 * gib, false},
		{"lower current limit exceeds floor", 15, 5*gib + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := PruneOptions{Now: start.Add(15 * time.Minute), Limits: config.Limits{MaxTotalGB: tc.limit}, Free: func(string) int64 { return 100*gib - tc.lost }}
			if got := s.PruneDue(opts); got != tc.due {
				t.Errorf("due = %v, want %v", got, tc.due)
			}
		})
	}
}

func TestPruneStampDoesNotOverwriteHardLink(t *testing.T) {
	s := newStore(t, nil)
	makeUnit(t, s, DerivedData, "a", "", 0)
	stamp := s.pruneStamp()
	if err := os.MkdirAll(filepath.Dir(stamp), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("important"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(target, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prune(PruneOptions{Force: true, Free: func(string) int64 { return 100 * gib }}); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "important" || !after.ModTime().Equal(before.ModTime()) {
		t.Error("prune changed a hard-linked file")
	}
}

func TestPruneDryRunPreservesStamp(t *testing.T) {
	s := newStore(t, nil)
	makeUnit(t, s, DerivedData, "a", "", 0)
	start := time.Now().Truncate(time.Second)
	opts := PruneOptions{Now: start, Limits: config.Limits{MaxTotalGB: 10}, Free: func(string) int64 { return 100 * gib }}
	if _, err := s.Prune(opts); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.pruneStamp())
	if err != nil {
		t.Fatal(err)
	}
	opts.Now, opts.DryRun = start.Add(7*time.Hour), true
	if _, err := s.Prune(opts); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(s.pruneStamp())
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(s.pruneStamp())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || !info.ModTime().Equal(start) {
		t.Error("dry run changed stamp")
	}
}
