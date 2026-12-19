package cli

import (
	"errors"

	"charm.land/huh/v2"
	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/selfupdate"
	"github.com/spf13/cobra"
)

type selfUninstallResult struct {
	Confirmed bool `json:"confirmed"`
}

func (r selfUninstallResult) Text() string {
	if r.Confirmed {
		return i18n.T("UninstallComplete", nil)
	}
	return ""
}

var (
	uninstallSelfHome      = selfupdate.UninstallHome
	cleanupSelfPathEntries = selfupdate.RemovePath
)

func (a *app) newSelfCommand() *cobra.Command {
	var uninstallYes bool
	selfCmd := &cobra.Command{
		Use:   "self",
		Short: i18n.T("SelfCmdShort", nil),
	}

	selfUpdateCmd := &cobra.Command{
		Use:   "update",
		Short: i18n.T("SelfUpdateShort", nil),
		RunE: func(cmd *cobra.Command, _ []string) error {
			result, err := selfupdate.UpdateManaged(cmd.Context(), a.updateURL, a.version, a.output.progressTo(cmd.OutOrStdout(), cmd.ErrOrStderr()))
			if err != nil {
				return err
			}
			return a.output.renderTo(cmd.OutOrStdout(), result)
		},
	}

	selfUninstallCmd := &cobra.Command{
		Use:   "uninstall",
		Short: i18n.T("SelfUninstallShort", nil),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.output.isJSON() && !uninstallYes {
				return &cjverr.UnsupportedForJSONError{Command: "self uninstall (without --yes)"}
			}
			if !uninstallYes && !stdinIsTerminal() {
				return errors.New(i18n.T("UninstallRequiresYes", nil))
			}
			confirm := uninstallYes
			if !confirm {
				if err := huh.NewConfirm().
					Title(i18n.T("ConfirmUninstall", nil)).
					Value(&confirm).
					Run(); err != nil {
					return err
				}
			}
			if !confirm {
				return nil
			}

			home, err := config.Home()
			if err != nil {
				return err
			}
			if _, err := uninstallSelfHome(home); err != nil {
				return err
			}
			cleanupSelfPathEntries()

			return a.output.renderTo(cmd.OutOrStdout(), selfUninstallResult{Confirmed: true})
		},
	}

	selfUninstallCmd.Flags().BoolVarP(&uninstallYes, "yes", "y", false, i18n.T("FlagSkipConfirm", nil))
	selfCmd.AddCommand(selfUpdateCmd, selfUninstallCmd)
	return selfCmd
}
