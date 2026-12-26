package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

const backupPassphraseEnv = "VESTA_BACKUP_PASSPHRASE"

var backupCmd = &cobra.Command{
	Use:   "backup",
	Short: "Back up a whole Vesta installation and restore it in another cluster",
}

var backupCreateCmd = &cobra.Command{
	Use:   "create",
	Short: "Save the whole installation to one encrypted file",
	Long: `Save projects, apps, settings, secrets, certificates, users and API keys to one file,
encrypted with a passphrase.

The data inside add-ons and volumes is not included. Without the passphrase the file
cannot be opened by anyone, so keep it somewhere other than next to the file.

The passphrase is asked for, or read from --passphrase-file or ` + backupPassphraseEnv + `.
An API key needs the admin scope.`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		file, _ := cmd.Flags().GetString("passphrase-file")
		passphrase, err := readPassphrase(file, true)
		if err != nil {
			return err
		}
		body, err := apiRequest("POST", "/api/v1/settings/backup", map[string]string{"passphrase": passphrase})
		if err != nil {
			return err
		}
		out, _ := cmd.Flags().GetString("out")
		if out == "" {
			out = "vesta-backup-" + time.Now().Format("2006-01-02-1504") + ".json"
		}
		// Written aside first, so a full disk cannot destroy the previous backup.
		if err := os.WriteFile(out+".part", body, 0o600); err != nil {
			return fmt.Errorf("writing %s: %w", out, err)
		}
		if err := os.Rename(out+".part", out); err != nil {
			return fmt.Errorf("writing %s: %w", out, err)
		}
		fmt.Printf("Saved to %s\n", out)
		return nil
	},
}

var backupRestoreCmd = &cobra.Command{
	Use:   "restore <file>",
	Short: "Add a backup's contents to the installation at --api-url",
	Long: `Add a backup's contents to the installation at --api-url.

Nothing that already exists is changed, so it is safe to run again. Apps come back stopped,
with their cron jobs held, so you can load your data first. Then run
"vesta backup start-apps". Use --start-apps to skip that wait.`,
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		raw, err := os.ReadFile(args[0])
		if err != nil {
			return err
		}
		if !json.Valid(raw) {
			return fmt.Errorf("%s is not a Vesta backup", args[0])
		}
		file, _ := cmd.Flags().GetString("passphrase-file")
		passphrase, err := readPassphrase(file, false)
		if err != nil {
			return err
		}
		preview, _ := cmd.Flags().GetBool("preview")
		startApps, _ := cmd.Flags().GetBool("start-apps")
		body, err := apiRequest("POST", "/api/v1/settings/backup/restore", map[string]interface{}{
			"passphrase": passphrase, "backup": json.RawMessage(raw), "preview": preview, "startApps": startApps,
		})
		if err != nil {
			return err
		}
		var r restoreReport
		if err := json.Unmarshal(body, &r); err != nil {
			return err
		}
		fmt.Print(r.String())
		if len(r.Failed) > 0 {
			return fmt.Errorf("%d item(s) could not be restored; fix the cause and run it again", len(r.Failed))
		}
		return nil
	},
}

var backupStartCmd = &cobra.Command{
	Use:          "start-apps",
	Short:        "Start the apps that a restore left stopped",
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		body, err := apiRequest("POST", "/api/v1/settings/backup/start-apps", nil)
		if err != nil {
			return err
		}
		var r struct {
			Started []string                         `json:"started"`
			Failed  []struct{ Object, Error string } `json:"failed"`
		}
		if err := json.Unmarshal(body, &r); err != nil {
			return err
		}
		fmt.Printf("Started %d app(s)\n", len(r.Started))
		for _, f := range r.Failed {
			fmt.Printf("  %s: %s\n", f.Object, f.Error)
		}
		if len(r.Failed) > 0 {
			return fmt.Errorf("%d app(s) could not be started", len(r.Failed))
		}
		return nil
	},
}

type restoreReport struct {
	Preview     bool   `json:"preview"`
	CreatedAt   string `json:"createdAt"`
	StoppedApps int    `json:"stoppedApps"`
	Items       []struct {
		Name              string
		Created, Existing int
	} `json:"items"`
	Failed   []struct{ Object, Error string } `json:"failed"`
	Warnings []string                         `json:"warnings"`
}

func (r restoreReport) String() string {
	var b strings.Builder
	added := "ADDED"
	if r.Preview {
		added = "TO ADD"
	}
	fmt.Fprintf(&b, "Backup from %s\n\n%-38s %8s %14s\n", r.CreatedAt, "", added, "ALREADY THERE")
	for _, i := range r.Items {
		fmt.Fprintf(&b, "%-38s %8d %14d\n", i.Name, i.Created, i.Existing)
	}
	for _, w := range r.Warnings {
		fmt.Fprintf(&b, "\n! %s\n", w)
	}
	for _, f := range r.Failed {
		fmt.Fprintf(&b, "\nx %s: %s\n", f.Object, f.Error)
	}
	switch {
	case r.Preview:
		b.WriteString("\nThis was a preview. Nothing was changed.\n")
	case r.StoppedApps > 0:
		fmt.Fprintf(&b, "\n%d app(s) are stopped. Load your data, then run: vesta backup start-apps\n", r.StoppedApps)
	}
	return b.String()
}

// readPassphrase takes it from a file, the environment or the terminal, in that order. It is
// never a flag: those show up in shell history and process lists.
func readPassphrase(file string, confirm bool) (string, error) {
	if file != "" {
		raw, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(raw), "\r\n"), nil
	}
	if p := os.Getenv(backupPassphraseEnv); p != "" {
		return p, nil
	}
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", fmt.Errorf("give the passphrase with --passphrase-file or %s", backupPassphraseEnv)
	}
	ask := func(prompt string) (string, error) {
		fmt.Fprint(os.Stderr, prompt)
		p, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(p), err
	}
	first, err := ask("Passphrase: ")
	if err != nil || !confirm {
		return first, err
	}
	again, err := ask("Again: ")
	if err != nil {
		return "", err
	}
	if first != again {
		return "", fmt.Errorf("the passphrases do not match")
	}
	return first, nil
}

func init() {
	for _, c := range []*cobra.Command{backupCreateCmd, backupRestoreCmd} {
		c.Flags().String("passphrase-file", "", "Read the passphrase from this file")
	}
	backupCreateCmd.Flags().String("out", "", "Output file (default vesta-backup-<date>.json)")
	backupRestoreCmd.Flags().Bool("preview", false, "Show what would be added and change nothing")
	backupRestoreCmd.Flags().Bool("start-apps", false, "Bring apps back running instead of stopped")
	backupCmd.AddCommand(backupCreateCmd, backupRestoreCmd, backupStartCmd)
	rootCmd.AddCommand(backupCmd)
}
