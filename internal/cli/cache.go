package cli

import (
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/MikeChongCan/super-build/internal/cache"
	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/doctor"
	"github.com/MikeChongCan/super-build/internal/model"
)

// pruneWait is how long `cache clean` waits for another cleanup.
const pruneWait = 5 * time.Minute

func (a *app) cacheCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "cache", Short: "Show and clean the cache folder"}
	open := func() (config.Settings, *cache.Store, error) {
		s, err := config.Load()
		if err != nil {
			return s, nil, err
		}
		store, err := cache.Open(s)
		return s, store, err
	}
	cmd.AddCommand(&cobra.Command{
		Use: "status", Short: "Show the size and the last use of every cache folder", Args: cobra.NoArgs,
		RunE: a.work("cache_status", func(*cobra.Command, []string) (*model.Result, error) {
			_, store, err := open()
			if err != nil {
				return nil, err
			}
			r := model.NewResult("cache_status")
			r.OK, r.CacheStatus = true, store.Status(time.Now())
			return r, nil
		}),
	})

	var dryRun, ensureCAS, ifDue bool
	limits := []struct {
		flag, usage string
		value       int
		field       func(*config.Limits) *int
	}{
		{"min-free-gb", "delete until the disk has this much free space", 0, func(l *config.Limits) *int { return &l.MinFreeGB }},
		{"max-total-gb", "delete the oldest DerivedData above this total", 0, func(l *config.Limits) *int { return &l.MaxTotalGB }},
		{"max-idle-days", "delete folders that were not used for this many days", 0, func(l *config.Limits) *int { return &l.MaxIdleDays }},
		{"cas-max-gb", "delete the compilation cache above this size", 0, func(l *config.Limits) *int { return &l.CASMaxGB }},
		{"host-tools-max-gb", "delete the oldest shared host tools above this size", 0, func(l *config.Limits) *int { return &l.HostToolsMaxGB }},
	}
	clean := &cobra.Command{
		Use: "clean", Short: "Delete old cache folders that super-build created", Args: cobra.NoArgs,
		Long: `Delete old cache folders that super-build created.

It never deletes a folder that it did not create, a folder that a build uses, or a folder that you
chose with an environment variable. After a build, cleanup runs in the background if the last scan was
at least 6 hours ago, or after 15 minutes if disk usage suggests the build folders grew past their limit.
This command waits up to 5 minutes for a running cleanup. A build waits for cleanup only when the disk is low.`,
		RunE: a.work("cache_clean", func(c *cobra.Command, _ []string) (*model.Result, error) {
			s, store, err := open()
			if err != nil {
				return nil, err
			}
			if ifDue {
				// Nobody waits for the result, so a signal can stop the scan at once. The next cleanup
				// removes what this one leaves in the trash.
				signal.Reset(os.Interrupt, syscall.SIGTERM)
			}
			for _, l := range limits {
				if !c.Flags().Changed(l.flag) {
					continue
				}
				if l.value < 0 {
					return nil, model.Errorf(model.CodeUsage, "--%s must be 0 or more", l.flag)
				}
				*l.field(&s.Limits) = l.value
			}
			opts := cache.PruneOptions{Limits: s.Limits, DryRun: dryRun, Force: !ifDue}
			if !ifDue {
				opts.Wait = pruneWait // a build may have started a cleanup in the background
			}
			rep, err := store.Prune(opts)
			if err != nil {
				return nil, err
			}
			r := model.NewResult("cache_clean")
			r.CleanReport = rep
			if ensureCAS && !dryRun {
				lock, err := store.LockShared(cache.CAS, cache.CASName, 5*time.Second)
				if err != nil {
					return r.Fail(err), nil
				}
				defer lock.Release()
				if _, err := store.Ensure(cache.CAS, cache.CASName, ""); err != nil {
					return r.Fail(err), nil
				}
			}
			r.OK = true
			return r, nil
		}),
	}
	clean.Flags().BoolVar(&ensureCAS, "ensure-cas-dir", false, "create the compilation cache after cleanup unless this is a dry run")
	clean.Flags().BoolVar(&ifDue, "if-due", false, "clean only when a scan is due or the disk is low")
	clean.Flags().BoolVar(&dryRun, "dry-run", false, "show what would be deleted, and delete nothing")
	for i := range limits {
		clean.Flags().IntVar(&limits[i].value, limits[i].flag, 0, limits[i].usage+" (default: the user config; 0 = no limit)")
	}
	cmd.AddCommand(clean)
	return cmd
}

func (a *app) doctorCmd() *cobra.Command {
	return &cobra.Command{
		Use: "doctor", Short: "Check the config, Xcode, the paths and the disk", Args: cobra.NoArgs,
		RunE: a.work("doctor", func(*cobra.Command, []string) (*model.Result, error) {
			return doctor.Run(a.repo, os.Getenv), nil
		}),
	}
}

func (a *app) targetsCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "targets", Short: "Show what can be built and where it can run"}
	cmd.AddCommand(&cobra.Command{
		Use: "list", Short: "List schemes, packages, simulators and devices", Args: cobra.NoArgs,
		RunE: a.work("targets_list", func(c *cobra.Command, _ []string) (*model.Result, error) {
			env, err := a.env()
			if err != nil {
				return nil, err
			}
			r := model.NewResult("targets_list")
			r.OK, r.Targets = true, doctor.ListTargets(c.Context(), env)
			return r, nil
		}),
	})
	return cmd
}
