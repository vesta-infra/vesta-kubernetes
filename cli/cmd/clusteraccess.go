package cmd

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"
)

// clusterAccessArgs changes one setting and nothing else. The version is the installed one:
// leaving it out would also upgrade Vesta.
func clusterAccessArgs(namespace, release, version string, enable bool) []string {
	return []string{"upgrade", release, chartRef, "--namespace", namespace, "--version", version,
		"--reset-then-reuse-values", "--set", fmt.Sprintf("clusterAccess.enabled=%t", enable),
		"--wait", "--timeout", "10m"}
}

// chartVersion reads the version out of `helm list -o json`.
func chartVersion(list []byte, release string) (string, error) {
	var releases []struct {
		Name  string `json:"name"`
		Chart string `json:"chart"`
	}
	if err := json.Unmarshal(list, &releases); err != nil {
		return "", fmt.Errorf("reading helm's list of releases: %w", err)
	}
	for _, r := range releases {
		if v, ok := strings.CutPrefix(r.Chart, "vesta-"); ok && r.Name == release {
			return v, nil
		}
	}
	return "", fmt.Errorf("no Vesta release named %q here; check --namespace and --release", release)
}

func setClusterAccess(cmd *cobra.Command, enable bool) error {
	if err := requireHelm(); err != nil {
		return err
	}
	ns, _ := cmd.Flags().GetString("namespace")
	release, _ := cmd.Flags().GetString("release")
	ver, _ := cmd.Flags().GetString("chart-version")
	dry, _ := cmd.Flags().GetBool("dry-run")
	if ver == "" {
		list, err := exec.Command("helm", "list", "--namespace", ns, "-o", "json").Output()
		if err != nil {
			return fmt.Errorf("helm list failed: %w", err)
		}
		if ver, err = chartVersion(list, release); err != nil {
			return err
		}
	}
	if err := runHelm(clusterAccessArgs(ns, release, ver, enable), dry); err != nil || dry {
		return err
	}
	if enable {
		fmt.Println("\nCluster access is on. Instance admins will find it under Cluster in the web UI.")
	} else {
		fmt.Println("\nCluster access is off, and its service account is removed.")
	}
	return nil
}

var clusterAccessCmd = &cobra.Command{
	Use:   "cluster-access",
	Short: "Turn full cluster access in the web UI on or off",
	Long: `Turn full cluster access in the web UI on or off. It is off by default.

When on, instance admins can browse and change every resource in the cluster and open a
kubectl terminal. This creates a service account with cluster-admin rights, so your own
kubeconfig needs to be cluster-admin too.`,
}

func init() {
	for _, c := range []*cobra.Command{
		{Use: "enable", Short: "Turn cluster access on", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error { return setClusterAccess(cmd, true) }},
		{Use: "disable", Short: "Turn cluster access off and remove its service account", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error { return setClusterAccess(cmd, false) }},
	} {
		c.Flags().String("namespace", "vesta-system", "Namespace Vesta is installed in")
		c.Flags().String("release", "vesta", "Helm release name")
		c.Flags().String("chart-version", "", "Chart version (default: the installed one)")
		c.Flags().Bool("dry-run", false, "Print the helm command without running it")
		clusterAccessCmd.AddCommand(c)
	}
	rootCmd.AddCommand(clusterAccessCmd)
}
