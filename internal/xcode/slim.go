package xcode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/MikeChongCan/super-build/internal/cache"
	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/proc"
)

// SlimMissing asks for a tool that super-build must not install itself. The reader is usually an
// agent, so the text says who decides.
const SlimMissing = "simslim is not installed, so simulators use much more memory than they need. " +
	"Ask the user if you may install it: brew install mobai-app/tap/simslim. " +
	"If the user does not want it, set slim = false under [simulator] in the user config"

// stopLimit is the time to stop a simulator after a failure, also when the command was cancelled.
const stopLimit = 30 * time.Second

type slimStatus struct {
	Disabled   int  `json:"managedDisabled"`
	Persistent bool `json:"persistent"`
	Dropped    []slimCategory
}

type slimCategory struct {
	ID     string   `json:"id"`
	Labels []string `json:"labels"`
}

// has reports whether a category id or the label of one service is in the list.
func has(categories []slimCategory, name string) bool {
	return slices.ContainsFunc(categories, func(c slimCategory) bool {
		return c.ID == name || slices.Contains(c.Labels, name)
	})
}

type simslim struct {
	bin string
	env []string
}

func (s simslim) run(ctx context.Context, args ...string) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	res, err := proc.Run(ctx, proc.RunOptions{Name: s.bin, Args: args, Env: s.env, Stdout: &stdout, Stderr: &stderr})
	if err != nil || res.TimedOut {
		return nil, ChildError(ctx, "simslim "+args[0], res, err)
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("simslim %s: exit code %d: %s", args[0], res.ExitCode, lastLines(stderr.String(), 3))
	}
	return stdout.Bytes(), nil
}

func (s simslim) read(ctx context.Context, into any, args ...string) error {
	out, err := s.run(ctx, append(args, "--json")...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(out, into); err != nil {
		return fmt.Errorf("simslim %s: %w", args[0], err)
	}
	return nil
}

func (s simslim) status(ctx context.Context, udid string) (st slimStatus, err error) {
	err = s.read(ctx, &st, "status", udid, "--dropped")
	return st, err
}

// slimSimulator starts the simulator without the background services that the project does not need.
// Slimming only saves memory, so a problem becomes a hint and never fails the command.
func (r *run) slimSimulator(ctx context.Context) {
	if !r.env.Settings.SlimSimulators || r.target.Platform != config.PlatformIOSSimulator {
		return
	}
	info := &model.SimulatorSlimInfo{State: model.SimulatorStock}
	r.res.SimulatorSlim = info
	udid := r.device
	if udid == "" {
		udid = deviceOf(r.cmd.destination)
	}
	if udid == "" {
		info.Reason = "--destination has no id="
		return
	}
	bin, err := exec.LookPath("simslim")
	if err != nil {
		info.Reason = "simslim is not installed"
		if !r.env.Settings.CI { // nobody there can answer
			r.res.Hints = append(r.res.Hints, SlimMissing)
		}
		return
	}
	start := time.Now()
	defer func() { r.res.Timing.PhasesMS["simulator"] = time.Since(start).Milliseconds() }()
	if err := r.slim(ctx, simslim{bin, EnvWithDeveloperDir(nil, r.sel.DeveloperDir)}, udid, info); err != nil {
		info.Reason = err.Error()
		r.res.Hints = append(r.res.Hints, "the simulator was not slimmed completely: "+err.Error())
	}
}

func (r *run) slim(ctx context.Context, tool simslim, udid string, info *model.SimulatorSlimInfo) (err error) {
	keep := r.env.Project.Simulator.Keep
	if len(keep) > 0 {
		var all []slimCategory
		if err := tool.read(ctx, &all, "profiles"); err != nil {
			return err
		}
		if !slices.ContainsFunc(all, func(c slimCategory) bool { return !slices.Contains(keep, c.ID) }) {
			info.Reason = "keep names every service"
			return nil
		}
		for _, name := range keep {
			if !has(all, name) { // a typing mistake would leave a service off
				return fmt.Errorf("[simulator] keep in %s has the name %q, which simslim does not know (see: simslim profiles)", config.ProjectFile, name)
			}
		}
	}

	// Another run can choose the same simulator. It must not install its app before our restart.
	lock, err := cache.LockSimulator(ctx, r.env.Settings.SlotsDir, unsafeName.ReplaceAllString(udid, "-"))
	if err != nil {
		return err
	}
	defer lock.Release()

	sims, err := ListSimulators(ctx, r.sel.DeveloperDir)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(sims, func(s model.SimulatorInfo) bool { return s.UDID == udid })
	if i < 0 {
		return fmt.Errorf("no simulator has the UDID %s", udid)
	}
	running := sims[i].State != "Shutdown"
	if !running {
		// Without this, a failure leaves a running stock simulator, which no later run may restart.
		defer func() {
			if err != nil {
				r.stopSimulator(ctx, udid)
			}
		}()
		// simslim knows the state of a simulator only while it runs.
		r.say("starting the simulator %s", sims[i].Name)
		if _, err := tool.run(ctx, "boot", udid); err != nil {
			return err
		}
	}
	st, err := tool.status(ctx, udid)
	if err != nil {
		return err
	}
	if st.Disabled == 0 {
		if running {
			// Somebody can be using it, and slimming restarts it.
			info.Reason = "it was already running, and slimming restarts it"
			r.res.Hints = append(r.res.Hints, fmt.Sprintf("the simulator %s runs with all background services. When nobody uses it: simslim on %s", sims[i].Name, udid))
			return nil
		}
		args := []string{"on", udid}
		if !st.Persistent { // old runtimes lose the change at a restart
			args = append(args, "--no-reboot")
		}
		r.say("slimming the simulator %s", sims[i].Name)
		if _, err := tool.run(ctx, args...); err != nil {
			return err
		}
		if st, err = tool.status(ctx, udid); err != nil {
			return err
		}
	}
	// An existing selection stays, because the user or another project made it. Only add to it.
	if off := slices.DeleteFunc(slices.Clone(keep), func(name string) bool { return !has(st.Dropped, name) }); len(off) > 0 {
		if _, err := tool.run(ctx, "enable", udid, strings.Join(off, ",")); err != nil {
			return err
		}
		if st, err = tool.status(ctx, udid); err != nil {
			return err
		}
	}
	info.Reason = fmt.Sprintf("%d background services are off", st.Disabled)
	if st.Disabled > 0 {
		info.State = model.SimulatorSlim
	}
	for _, c := range st.Dropped {
		info.Disabled = append(info.Disabled, c.ID)
	}
	return nil
}

func (r *run) stopSimulator(ctx context.Context, udid string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopLimit)
	defer cancel()
	_, _ = proc.Run(ctx, proc.RunOptions{Name: "xcrun", Args: []string{"simctl", "shutdown", udid}, Env: EnvWithDeveloperDir(nil, r.sel.DeveloperDir)})
}
