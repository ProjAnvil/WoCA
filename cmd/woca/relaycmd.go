// relaycmd.go builds `woca relay login|status|disconnect` plus the OAuth
// device-flow login the remote-relay posture uses.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/projanvil/woca/internal/oauth"
	"github.com/projanvil/woca/internal/relayclient"
	"github.com/projanvil/woca/internal/session"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
	"github.com/projanvil/woca/internal/webgui"
	"github.com/spf13/cobra"
)

// newRelayCmd builds `woca relay connect|status|disconnect` (design §3.2):
// connect persists the relay coordinates (key encrypted via the settings
// secrets mechanism), serve picks them up automatically; status reads the
// local status API; disconnect stops the live tunnel and clears the
// configuration.
func newRelayCmd(svc *relayclient.Service) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "relay",
		Short: "Manage the personal remote relay (connect | status | disconnect)",
	}
	// Same --db/WOCA_DB pattern as `woca config` (parsed at Execute time).
	open := func(cmd *cobra.Command) (*settingsstore.Store, error) {
		dbTarget, _ := cmd.Flags().GetString("db")
		if dbTarget == "" {
			dbTarget = os.Getenv("WOCA_DB")
		}
		st, err := settingsstore.Open(dbTarget)
		if err != nil {
			return nil, err
		}
		if st == nil {
			return nil, fmt.Errorf("settings database disabled (--db none)")
		}
		return st, nil
	}
	serverFlag := func(sub *cobra.Command) {
		sub.Flags().String("server", "http://"+webgui.DefaultAddr, "local woca serve base URL for live status/disconnect")
	}

	connect := &cobra.Command{
		Use:   "connect",
		Short: "Connect this machine's woca to a woca-relay (persists --url and --key)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			url, _ := cmd.Flags().GetString("url")
			key, _ := cmd.Flags().GetString("key")
			if url == "" || key == "" {
				return fmt.Errorf("relay connect requires --url and --key")
			}
			if !strings.HasPrefix(key, relayclient.KeyPrefix) {
				return fmt.Errorf("relay keys start with %q", relayclient.KeyPrefix)
			}
			st, err := open(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			if err := relayclient.SaveConfig(st, url, key); err != nil {
				return err
			}
			fmt.Println("relay configured — `woca serve` connects automatically (restart a running serve)")
			return nil
		},
	}
	connect.Flags().String("url", os.Getenv(relayclient.EnvRelayURL), "relay base URL, e.g. https://relay.example.com (env WOCA_RELAY_URL)")
	connect.Flags().String("key", os.Getenv(relayclient.EnvRelayKey), "wcr_ rendezvous key (env WOCA_RELAY_KEY)")
	cmd.AddCommand(connect)

	status := &cobra.Command{
		Use:   "status",
		Short: "Show the relay tunnel status (live when serve is running)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			addr, _ := cmd.Flags().GetString("server")
			if live, err := fetchRelayStatus(addr); err == nil {
				printRelayStatus(live)
				return nil
			}
			// Serve is not running (or older): fall back to the persisted
			// configuration so the answer is still useful.
			st, err := open(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			svc.SetSettings(st)
			printRelayStatus(svc.Status())
			return nil
		},
	}
	serverFlag(status)
	cmd.AddCommand(status)

	disconnect := &cobra.Command{
		Use:   "disconnect",
		Short: "Stop the relay tunnel and clear the persisted configuration",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := open(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			if err := relayclient.ClearConfig(st); err != nil {
				return err
			}
			// Best effort: stop the live tunnel too (serve may not run).
			addr, _ := cmd.Flags().GetString("server")
			req, err := http.NewRequest(http.MethodPost, addr+"/api/relay/disconnect", nil)
			if err == nil {
				if resp, err := http.DefaultClient.Do(req); err == nil {
					_ = resp.Body.Close()
				}
			}
			fmt.Println("relay disconnected")
			return nil
		},
	}
	serverFlag(disconnect)
	cmd.AddCommand(disconnect)
	return cmd
}

// fetchRelayStatus reads the live status from a running local serve.
func fetchRelayStatus(server string) (relayclient.Status, error) {
	var st relayclient.Status
	resp, err := http.Get(server + "/api/relay/status")
	if err != nil {
		return st, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return st, fmt.Errorf("status API: HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return st, err
	}
	return st, nil
}

// printRelayStatus renders the status for terminals.
func printRelayStatus(st relayclient.Status) {
	fmt.Printf("configured: %v\n", st.Configured)
	if st.KeyPrefix != "" {
		fmt.Printf("key_prefix: %s\n", st.KeyPrefix)
	}
	fmt.Printf("connected: %v\n", st.Connected)
	if st.Generation != "" {
		fmt.Printf("generation: %s\n", st.Generation)
	}
	fmt.Printf("revoked: %v\n", st.Revoked)
	if st.LastError != "" {
		fmt.Printf("last_error: %s\n", st.LastError)
	}
	fmt.Printf("served: %d\n", st.Served)
}

// login runs the OAuth device flow and saves the token.
func login(ctx context.Context) error {
	cfg := oauth.Config{
		ClientID:       os.Getenv("WOCA_OAUTH_CLIENT_ID"),
		DeviceEndpoint: os.Getenv("WOCA_OAUTH_DEVICE_ENDPOINT"),
		TokenEndpoint:  os.Getenv("WOCA_OAUTH_TOKEN_ENDPOINT"),
	}
	if cfg.ClientID == "" || cfg.DeviceEndpoint == "" || cfg.TokenEndpoint == "" {
		return fmt.Errorf("login requires WOCA_OAUTH_CLIENT_ID, WOCA_OAUTH_DEVICE_ENDPOINT, and WOCA_OAUTH_TOKEN_ENDPOINT")
	}
	dev, err := oauth.BeginDeviceFlow(ctx, cfg)
	if err != nil {
		return err
	}
	fmt.Printf("Open %s and enter code: %s\n", dev.VerificationURI, dev.UserCode)
	tok, err := oauth.PollDeviceToken(ctx, cfg, dev, func(s string) {
		fmt.Fprintln(os.Stderr, s)
	})
	if err != nil {
		return err
	}
	dir := filepath.Join(session.DefaultDir())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(tok, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "credentials.json"), data, 0o600); err != nil {
		return err
	}
	fmt.Println("Logged in. Credentials saved to", filepath.Join(dir, "credentials.json"))
	return nil
}
