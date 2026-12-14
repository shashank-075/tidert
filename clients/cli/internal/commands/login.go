package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/tidert/tidert/clients/cli/internal/client"
)

func NewLogin() *cobra.Command {
	var token string
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Sign in to a runtime with a token",
		Long: "Save the token the CLI sends to a runtime that has authentication on: " +
			"a token from the identity provider the runtime trusts (auth.issuer). " +
			"Pass it with --token, pipe it on stdin, or type it when asked. The " +
			"runtime checks it before it is saved to ~/.tide/credentials.json. " +
			"TIDE_TOKEN, when set, is used instead of the saved token.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if token == "" {
				t, err := readToken(cmd.InOrStdin())
				if err != nil {
					return err
				}
				token = t
			}
			return runLogin(cmd.Context(), cmd.OutOrStdout(), token)
		},
	}
	cmd.Flags().StringVar(&token, "token", "", "the token to save")
	return cmd
}

func NewLogout() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Forget the local tide credentials",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := client.DeleteCredentials(); err != nil {
				return err
			}
			fmt.Println("✓ logged out (local credentials removed)")
			return nil
		},
	}
}

func NewWhoami() *cobra.Command {
	return &cobra.Command{
		Use:   "whoami",
		Short: "Show the currently signed-in account",
		RunE: func(cmd *cobra.Command, args []string) error {
			creds, err := client.LoadCredentials()
			if err != nil {
				return err
			}
			if creds == nil || creds.AccessToken == "" {
				fmt.Println("not signed in — run `tide login`")
				return nil
			}
			label := lipgloss.NewStyle().Bold(true)
			muted := lipgloss.NewStyle().Foreground(lipgloss.Color("#9a9aa3"))
			if creds.Email != "" {
				fmt.Printf("%s %s\n", label.Render("email   "), creds.Email)
			}
			if creds.Name != "" {
				fmt.Printf("%s %s\n", label.Render("name    "), creds.Name)
			}
			if creds.UserID != "" {
				fmt.Printf("%s %s\n", label.Render("user_id "), muted.Render(creds.UserID))
			}
			if creds.ExpiresAt > 0 {
				exp := time.Unix(int64(creds.ExpiresAt), 0).Local()
				remaining := time.Until(exp).Round(time.Second)
				status := muted.Render(exp.Format(time.RFC3339))
				if remaining < 0 {
					status = lipgloss.NewStyle().Foreground(lipgloss.Color("#ff4e4e")).Render("EXPIRED — run `tide login`")
				} else {
					status = fmt.Sprintf("%s (in %s)", status, remaining)
				}
				fmt.Printf("%s %s\n", label.Render("expires "), status)
			}
			return nil
		},
	}
}

func readToken(in io.Reader) (string, error) {
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprint(os.Stderr, "Token: ")
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	b, err := io.ReadAll(in)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func runLogin(ctx context.Context, out io.Writer, token string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return fmt.Errorf("no token: pass --token, or pipe it on stdin")
	}
	creds := client.CredentialsFromToken(token)
	if creds.IsExpired(0) {
		return fmt.Errorf("this token has already expired")
	}
	url, err := client.DiscoverAndPing(ctx, 0)
	if err != nil {
		return fmt.Errorf("%w\n\nIs the runtime running?", err)
	}
	c, err := client.New(clientOptions(url, creds))
	if err != nil {
		return err
	}
	if _, err := c.ListApps(ctx, false); err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized {
			return fmt.Errorf("the runtime at %s refused this token", url)
		}
		return fmt.Errorf("checking the token: %w", err)
	}
	if err := client.SaveCredentials(creds); err != nil {
		return fmt.Errorf("save credentials: %w", err)
	}
	who := creds.Email
	if who == "" {
		who = creds.UserID
	}
	if who == "" {
		who = "this token"
	}
	fmt.Fprintf(out, "✓ signed in to %s as %s\n", url, who)
	return nil
}
