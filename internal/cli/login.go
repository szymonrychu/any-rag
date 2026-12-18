package cli

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/login"
)

// WithBrowserOpener replaces how 'login --browser' launches the browser (tests inject one).
func WithBrowserOpener(f func(url string) error) RootOption {
	return func(d *rootDeps) { d.openBrowser = f }
}

// openBrowser launches the system browser; only http(s) URLs are opened.
func openBrowser(url string) error {
	if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		return errors.New("refusing to open a non-http URL")
	}
	var c *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = exec.Command("open", url)
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		c = exec.Command("xdg-open", url)
	}
	return c.Start()
}

// revokeTimeout bounds the revocation at logout, which is only best effort.
const revokeTimeout = 5 * time.Second

// loginTarget returns what login and logout need: the config, the cache and the identity provider.
func loginTarget(cmd *cobra.Command) (*config.Config, *login.Cache, login.Params, error) {
	cfg, err := loadConfig(cmd)
	if err != nil {
		return nil, nil, login.Params{}, err
	}
	if cfg.Remote.URL == "" {
		return nil, nil, login.Params{}, &ConfigError{Err: errors.New("remote.url is not set: there is no remote to log in to")}
	}
	c, err := login.DefaultCache()
	if err != nil {
		return nil, nil, login.Params{}, err
	}
	return cfg, c, login.Params{Issuer: cfg.Auth.OIDC.Issuer, ClientID: cfg.Auth.OIDC.ClientID}, nil
}

func newLoginCmd(deps *rootDeps) *cobra.Command {
	var browser, device bool
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Sign in to the remote instance and cache the token",
		Long: "Obtain a token for remote.url from the identity provider (auth.oidc.issuer, auth.oidc.client_id) and cache it, " +
			"readable only by you, in the user config directory. The default is the device authorization grant, which works " +
			"over SSH and without a browser; --browser uses a loopback redirect with PKCE. For CI set ANY_RAG_REMOTE__TOKEN instead.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if browser && device {
				return &UsageError{Err: errors.New("--browser and --device are mutually exclusive")}
			}
			cfg, cache, p, err := loginTarget(cmd)
			if err != nil {
				return err
			}
			if p.Issuer == "" || p.ClientID == "" {
				return &ConfigError{Err: errors.New("login needs auth.oidc.issuer and auth.oidc.client_id")}
			}
			var e login.Entry
			if browser {
				e, err = login.Browser(cmd.Context(), p, cmd.ErrOrStderr(), deps.openBrowser)
			} else {
				e, err = login.Device(cmd.Context(), p, cmd.ErrOrStderr())
			}
			if err != nil {
				return err
			}
			if err := cache.Save(cfg.Remote.URL, e); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "logged in to %s\n", cfg.Remote.URL)
			return err
		},
	}
	cmd.Flags().BoolVar(&browser, "browser", false, "sign in through the browser (loopback redirect with PKCE)")
	cmd.Flags().BoolVar(&device, "device", false, "sign in with the device authorization grant (the default)")
	return cmd
}

func newLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Revoke and forget the cached token of the remote instance",
		Long: "Revoke the cached refresh token at the identity provider that issued it (RFC 7009) and delete it from the cache. " +
			"If the identity provider cannot be reached a warning is printed and the cached token is deleted all the same.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, cache, p, err := loginTarget(cmd)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), revokeTimeout)
			defer cancel()
			gone, revokeErr, err := login.Logout(ctx, cache, cfg.Remote.URL, p)
			if revokeErr != nil {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not revoke the token at the identity provider: %v\n", revokeErr)
			}
			if err != nil {
				return err
			}
			msg := "logged out of %s\n"
			if !gone {
				msg = "no cached login for %s\n"
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), msg, cfg.Remote.URL)
			return err
		},
	}
}
