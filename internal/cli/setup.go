package cli

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/MikeChongCan/super-build/internal/config"
	"github.com/MikeChongCan/super-build/internal/model"
	"github.com/MikeChongCan/super-build/internal/skill"
	"github.com/MikeChongCan/super-build/internal/version"
	"github.com/MikeChongCan/super-build/internal/xcode"
)

func (a *app) initCmd() *cobra.Command {
	var req xcode.TargetRequest
	var force bool
	cmd := &cobra.Command{
		Use: "init", Short: "Find the project and write " + config.ProjectFile, Args: cobra.NoArgs,
		RunE: a.work("init", func(c *cobra.Command, _ []string) (*model.Result, error) {
			s, err := config.Load()
			if err != nil {
				return nil, err
			}
			env, err := xcode.LoadMachine(s) // without the old project config, which --force replaces
			if err != nil {
				return nil, err
			}
			if env.RepoRoot, err = xcode.ResolveRepoRoot(a.repo); err != nil {
				return nil, err
			}
			path := filepath.Join(env.RepoRoot, config.ProjectFile)
			exists := model.Errorf(model.CodeConfigExists, "%s exists; nothing changed", path)
			exists.RetryFlags = []string{"--force"}
			exists.NextSteps = []string{"Edit " + path}
			if _, err := os.Lstat(path); err == nil && !force {
				return nil, exists
			}
			t, err := xcode.ResolveTarget(env, req)
			if err != nil {
				return nil, err
			}
			if filepath.IsAbs(t.Rel) {
				return nil, model.Errorf(model.CodeUsage, "%s is outside the repository", t.Rel)
			}
			if t.Platform == "" {
				if err := xcode.NeedXcode(env); err != nil {
					return nil, err
				}
				sel, err := xcode.SelectXcode(env)
				if err != nil {
					return nil, err
				}
				if t.Platform, err = xcode.DetectPlatform(c.Context(), env, sel, t); err != nil {
					return nil, err
				}
			}
			r := model.NewResult("init")
			r.Init = &model.InitReport{ConfigPath: path, Scheme: t.Scheme, Platform: t.Platform}
			if t.Workspace {
				r.Init.Workspace = t.Rel
			} else {
				r.Init.Project = t.Rel
			}
			data, err := config.NewProjectFile(t.Scheme, config.Scheme{Project: r.Init.Project, Workspace: r.Init.Workspace, Platform: t.Platform})
			if err != nil {
				return nil, err
			}
			if err := writeFile(path, data, force); errors.Is(err, fs.ErrExist) {
				return nil, exists
			} else if err != nil {
				return nil, err
			}
			r.OK, r.Message = true, "wrote "+path
			r.NextSteps = []string{"git add " + config.ProjectFile}
			if xcode.NeedXcode(env) == nil {
				r.NextSteps = append([]string{"super-build xcode build"}, r.NextSteps...)
			}
			return r, nil
		}),
	}
	targetFlags(cmd, &req)
	cmd.Flags().BoolVar(&force, "force", false, "replace an existing "+config.ProjectFile)
	return cmd
}

// writeFile writes a new file. It replaces an existing one only with replace.
func writeFile(path string, data []byte, replace bool) error {
	mode := os.O_CREATE | os.O_WRONLY | os.O_EXCL
	if replace {
		mode = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	}
	f, err := os.OpenFile(path, mode, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

func (a *app) skillCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "skill", Short: "Print the instructions for a coding agent (SKILL.md)", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			// Always Markdown, also in a pipe. Only an explicit --json changes that.
			if !a.asJSON && a.format != "json" {
				_, err := a.stdout.Write(skill.Text)
				return err
			}
			r := model.NewResult("skill")
			r.OK, r.Skill = true, &model.SkillReport{Text: string(skill.Text)}
			a.finish(r)
			return nil
		},
	}
	var dir string
	var force bool
	install := &cobra.Command{
		Use: "install", Short: "Write the instructions to DIR/super-build/SKILL.md", Args: cobra.NoArgs,
		RunE: a.work("skill_install", func(*cobra.Command, []string) (*model.Result, error) {
			path, changed, err := skill.Install(dir, force)
			if err != nil {
				return nil, err
			}
			r := model.NewResult("skill_install")
			r.OK, r.Skill, r.Message = true, &model.SkillReport{Path: path, Changed: changed}, "wrote "+path
			if !changed {
				r.Message = path + " is up to date"
			}
			return r, nil
		}),
	}
	install.Flags().StringVar(&dir, "dir", filepath.Join(".claude", "skills"), "skills folder of the agent")
	install.Flags().BoolVar(&force, "force", false, "replace a file with different text")
	cmd.AddCommand(install)
	return cmd
}

type flagInfo struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	Default    string `json:"default,omitempty"`
	Repeatable bool   `json:"repeatable,omitempty"`
	Usage      string `json:"usage"`
}

type commandInfo struct {
	Usage string     `json:"usage"`
	Short string     `json:"short"`
	Flags []flagInfo `json:"flags"`
}

// Description is the output of `super-build schema`.
type Description struct {
	SchemaVersion int                `json:"schema_version"`
	Version       string             `json:"version"`
	GlobalFlags   []flagInfo         `json:"global_flags"`
	Commands      []commandInfo      `json:"commands"`
	ExitCodes     []model.ExitInfo   `json:"exit_codes"`
	ErrorCodes    []model.ErrorInfo  `json:"error_codes"`
	Environment   []config.EnvInfo   `json:"environment"`
	Result        *jsonschema.Schema `json:"result_schema"`
	Job           *jsonschema.Schema `json:"job_schema"` // of the MCP job tools
	ProjectConfig *jsonschema.Schema `json:"project_config_schema"`
	UserConfig    *jsonschema.Schema `json:"user_config_schema"`
}

// describe builds the description from the commands and the Go types, so it cannot be out of date.
func describe(root *cobra.Command) (*Description, error) {
	d := &Description{
		SchemaVersion: model.SchemaVersion, Version: version.String(), GlobalFlags: flagsOf(root.PersistentFlags()),
		ExitCodes: model.ExitInfos, ErrorCodes: model.ErrorInfos, Environment: config.EnvInfos,
	}
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Runnable() {
			d.Commands = append(d.Commands, commandInfo{c.UseLine(), c.Short, flagsOf(c.LocalNonPersistentFlags())})
		}
		for _, sub := range c.Commands() {
			if sub.Name() != "help" {
				walk(sub)
			}
		}
	}
	walk(root)
	var err error
	if d.Result, err = jsonschema.For[model.Result](nil); err != nil {
		return nil, err
	}
	if d.Job, err = jsonschema.For[model.JobSnapshot](nil); err != nil {
		return nil, err
	}
	if d.ProjectConfig, err = jsonschema.For[config.Project](nil); err != nil {
		return nil, err
	}
	zero, maxSeconds := float64(0), float64(config.MaxTurnSeconds)
	d.UserConfig, err = jsonschema.For[config.User](&jsonschema.ForOptions{
		TypeSchemas: map[reflect.Type]*jsonschema.Schema{
			reflect.TypeFor[config.MaxTurnValue](): {OneOf: []*jsonschema.Schema{
				{Type: "string"},
				{Type: "integer", Minimum: &zero, Maximum: &maxSeconds},
			}},
		},
	})
	return d, err
}

func flagsOf(set *pflag.FlagSet) []flagInfo {
	out := []flagInfo{}
	set.VisitAll(func(f *pflag.Flag) {
		if f.Name == "help" {
			return
		}
		info := flagInfo{Name: "--" + f.Name, Type: f.Value.Type(), Default: f.DefValue, Usage: f.Usage}
		if info.Type == "stringArray" {
			info.Type, info.Default, info.Repeatable = "string", "", true
		}
		out = append(out, info)
	})
	return out
}

func (a *app) schemaCmd() *cobra.Command {
	return &cobra.Command{
		Use: "schema", Short: "Print all commands, flags, codes, results and config keys as JSON", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			d, err := describe(c.Root())
			if err != nil {
				return err
			}
			writeJSON(a.stdout, d)
			return nil
		},
	}
}
