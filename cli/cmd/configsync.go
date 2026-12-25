package cmd

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

var configCmd = &cobra.Command{
	Use:   "config",
	Short: "Keep a project's apps in git as YAML",
	Long: `Describe a project's apps in YAML files in a git repository, and sync them into Vesta.

Vesta changes only the settings the files mention. Leave image tags out of them and
"vesta deploy" keeps choosing the tag.

  vesta config export --project shop > apps.yaml      # then commit it
  vesta config add acme/config --project shop --path deploy
  vesta config sync --project shop`,
}

type configSource struct {
	ID         string `json:"id"`
	Repository string `json:"repository"`
	Branch     string `json:"branch"`
	Path       string `json:"path"`
	AutoSync   bool   `json:"autoSync"`
	Commit     string `json:"commit"`
	Status     string `json:"status"`
	Error      string `json:"error"`
	Apps       []struct {
		Name    string `json:"name"`
		Action  string `json:"action"`
		Changes []struct {
			Path string          `json:"path"`
			From json.RawMessage `json:"from"`
			To   json.RawMessage `json:"to"`
		} `json:"changes"`
	} `json:"apps"`
}

func configPath(cmd *cobra.Command) (string, error) {
	project, _ := cmd.Flags().GetString("project")
	if project == "" {
		return "", fmt.Errorf("--project is required")
	}
	return "/api/v1/projects/" + url.PathEscape(project), nil
}

func listConfigSources(base string) ([]configSource, error) {
	raw, err := apiRequest("GET", base+"/config-sources", nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Items []configSource `json:"items"`
	}
	return out.Items, json.Unmarshal(raw, &out)
}

// pickConfigSource finds a source by id or repository; with one source neither is needed.
func pickConfigSource(sources []configSource, args []string) (configSource, error) {
	var found []configSource
	for _, s := range sources {
		if len(args) == 0 || s.ID == args[0] || strings.EqualFold(s.Repository, args[0]) {
			found = append(found, s)
		}
	}
	switch {
	case len(found) == 1:
		return found[0], nil
	case len(sources) == 0:
		return configSource{}, fmt.Errorf(`this project syncs nothing from git; add a repository with "vesta config add"`)
	case len(found) == 0:
		return configSource{}, fmt.Errorf("this project does not sync from %s", args[0])
	}
	return configSource{}, fmt.Errorf(`several sources match; name one by its id from "vesta config list"`)
}

// printConfigSource shows what differs, and fails on an error so that scripts notice.
func printConfigSource(s configSource) error {
	for _, a := range s.Apps {
		what := map[string]string{"": "matches git", "create": "not created yet", "update": "differs from git",
			"delete": "removed from git, will be deleted", "release": "removed from git, will stay"}[a.Action]
		fmt.Printf("%s: %s\n", a.Name, what)
		for _, c := range a.Changes {
			fmt.Printf("    %s: %s -> %s\n", c.Path, c.From, c.To)
		}
	}
	if s.Error != "" {
		return fmt.Errorf("%s", s.Error)
	}
	return nil
}

var configListCmd = &cobra.Command{
	Use: "list", Short: "List the repositories a project syncs from", Args: cobra.NoArgs, SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		base, err := configPath(cmd)
		if err != nil {
			return err
		}
		sources, err := listConfigSources(base)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tREPOSITORY\tBRANCH\tFOLDER\tAUTOMATIC\tSTATUS")
		for _, s := range sources {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%t\t%s\n", s.ID, s.Repository, s.Branch, orDash(s.Path), s.AutoSync, s.Status)
		}
		return w.Flush()
	},
}

var configAddCmd = &cobra.Command{
	Use: "add <repository>", Short: "Sync apps from a repository", Args: cobra.ExactArgs(1), SilenceUsage: true,
	Long: `Sync apps from a repository that one of Vesta's git connections can read.

Without --auto nothing changes yet: the differences are shown, and "vesta config sync"
applies them.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		base, err := configPath(cmd)
		if err != nil {
			return err
		}
		body := map[string]interface{}{"repository": args[0]}
		for _, f := range []string{"provider", "host", "branch", "path"} {
			body[f], _ = cmd.Flags().GetString(f)
		}
		body["autoSync"], _ = cmd.Flags().GetBool("auto")
		body["prune"], _ = cmd.Flags().GetBool("prune")
		return configCall("POST", base+"/config-sources", body)
	},
}

func configCall(method, path string, body interface{}) error {
	raw, err := apiRequest(method, path, body)
	if err != nil {
		return err
	}
	var s configSource
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	return printConfigSource(s)
}

func onConfigSource(use, short, long string, run func(base string, s configSource) error) *cobra.Command {
	return &cobra.Command{Use: use + " [repository or id]", Short: short, Long: long, Args: cobra.MaximumNArgs(1), SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			base, err := configPath(cmd)
			if err != nil {
				return err
			}
			sources, err := listConfigSources(base)
			if err != nil {
				return err
			}
			s, err := pickConfigSource(sources, args)
			if err != nil {
				return err
			}
			return run(base+"/config-sources/"+s.ID, s)
		}}
}

var configExportCmd = &cobra.Command{
	Use: "export", Short: "Print a project's apps as YAML to put in git", Args: cobra.NoArgs, SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		base, err := configPath(cmd)
		if err != nil {
			return err
		}
		app, _ := cmd.Flags().GetString("app")
		raw, err := apiRequest("GET", base+"/config-export?app="+url.QueryEscape(app), nil)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(raw)
		return err
	},
}

func init() {
	diff := onConfigSource("diff", "Read git now and show what a sync would change", "", func(path string, _ configSource) error {
		return configCall("POST", path+"/check", nil)
	})
	sync := onConfigSource("sync", "Make a project's apps match git",
		`Make a project's apps match git, including settings that were changed in Vesta since.
Every change is tried first, and nothing is applied if one is refused.`, func(path string, _ configSource) error {
			return configCall("POST", path+"/sync", nil)
		})
	remove := onConfigSource("remove", "Stop syncing from a repository; its apps stay", "", func(path string, s configSource) error {
		if _, err := apiRequest("DELETE", path, nil); err != nil {
			return err
		}
		fmt.Printf("No longer syncing from %s. Its apps were left as they are.\n", s.Repository)
		return nil
	})
	f := configAddCmd.Flags()
	f.String("provider", "github", "github, gitlab or bitbucket")
	f.String("host", "", "git server, for a self-managed one")
	f.String("branch", "main", "branch to follow")
	f.String("path", "", "folder that holds the files (default: the whole repository)")
	f.Bool("auto", false, "apply an app whenever its file changes in git")
	f.Bool("prune", false, "delete an app when it is removed from git")
	configExportCmd.Flags().String("app", "", "only this app")

	configCmd.PersistentFlags().String("project", "", "project")
	configCmd.AddCommand(configListCmd, configAddCmd, diff, sync, remove, configExportCmd)
	rootCmd.AddCommand(configCmd)
}
