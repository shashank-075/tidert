package commands

import (
	"context"
	"fmt"
	"io"
	"os"
	"text/tabwriter"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"

	"github.com/tidert/tidert/clients/cli/internal/client"
)

func NewList() *cobra.Command {
	var includeDisabled bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List installed tide apps",
		Long:  "Show every app the daemon knows about. Use --all to include disabled apps.",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runList(cmd.Context(), cmd.OutOrStdout(), includeDisabled)
		},
	}
	cmd.Flags().BoolVarP(&includeDisabled, "all", "a", false, "include disabled apps")
	return cmd
}

func runList(ctx context.Context, out io.Writer, includeDisabled bool) error {
	creds, err := loadFreshCreds(ctx)
	if err != nil {
		return err
	}
	url, err := client.DiscoverAndPing(ctx, 0)
	if err != nil {
		if client.IsUnreachable(err) {
			return fmt.Errorf("%w\n\nIs the daemon running? Try: tided -config ~/.tide/config.yaml run", err)
		}
		return err
	}

	c, err := client.New(clientOptions(url, creds))
	if err != nil {
		return err
	}

	apps, err := c.ListApps(ctx, includeDisabled)
	if err != nil {
		return fmt.Errorf("list apps: %w", err)
	}
	if len(apps) == 0 && !includeDisabled {
		if all, err := c.ListApps(ctx, true); err == nil && len(all) > 0 {
			fmt.Fprintf(out, "no enabled apps; %d disabled (tide list --all)\n", len(all))
			return nil
		}
	}
	if len(apps) == 0 {
		fmt.Fprintln(out, "no apps installed (try: tide install <source>)")
		return nil
	}
	renderAppsTable(out, apps)
	return nil
}

func tokenFromCreds(c *client.Credentials) string {
	if c == nil {
		return ""
	}
	return c.AccessToken
}

var (
	hdrStyle      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("39"))
	mutedStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	enabledStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	disabledStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("196"))
	byokOnStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
)

func renderAppsTable(w io.Writer, apps []client.App) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
		hdrStyle.Render("APP_ID"),
		hdrStyle.Render("NAME"),
		hdrStyle.Render("VERSION"),
		hdrStyle.Render("ENABLED"),
		hdrStyle.Render("BYOK"),
		hdrStyle.Render("CATEGORY"),
	)
	for _, a := range apps {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			a.AppID,
			a.Name,
			a.Version,
			renderEnabled(a.Enabled),
			renderBYOK(a.BYOK),
			renderCategory(a.Category),
		)
	}
	_ = tw.Flush()
}

func renderEnabled(b bool) string {
	if b {
		return enabledStyle.Render("ON")
	}
	return disabledStyle.Render("OFF")
}

func renderBYOK(b bool) string {
	if b {
		return byokOnStyle.Render("YES")
	}
	return mutedStyle.Render("no")
}

func renderCategory(s string) string {
	if s == "" {
		return mutedStyle.Render("—")
	}
	return s
}

func FprintErrln(args ...any) {
	_, _ = fmt.Fprintln(os.Stderr, args...)
}
