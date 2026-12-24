// mcpplugin.go builds the mcp-auth and config subcommands: MCP server
// OAuth login and the settings-inspection command.

package main

import (
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/projanvil/woca/engine/agentbuild"
	"github.com/projanvil/woca/engine/mcp"
	"github.com/projanvil/woca/engine/settings"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
	"github.com/spf13/cobra"
)

// newMcpAuthCmd builds `woca mcp auth <name> <https-endpoint>`: run the MCP
// OAuth flow for an HTTP-transport server and store the token encrypted.
func newMcpAuthCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "MCP server utilities",
	}
	auth := &cobra.Command{
		Use:   "auth <name> <https-endpoint>",
		Short: "Authorize an MCP server via OAuth (stores the token encrypted)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			dbTarget, _ := cmd.Flags().GetString("db")
			if dbTarget == "" {
				dbTarget = os.Getenv("WOCA_DB")
			}
			st, err := settingsstore.Open(dbTarget)
			if err != nil {
				return err
			}
			if st == nil {
				return fmt.Errorf("settings database disabled (--db none)")
			}
			flow := mcp.OAuthFlow{
				ServerName: args[0],
				Endpoint:   args[1],
				Client:     &http.Client{Timeout: 15 * time.Second},
				OpenBrowser: func(u string) error {
					agentbuild.OpenBrowser(u)
					return nil
				},
				SaveToken: func(token string) error {
					return st.SetSecret(mcp.McpTokenSecretPrefix+args[0]+"_token", token)
				},
			}
			fmt.Printf("Authorizing MCP server %s (%s) — a browser window should open…\n", args[0], args[1])
			if err := mcp.RunOAuth(cmd.Context(), flow); err != nil {
				return err
			}
			fmt.Println("Authorized. Connect with --mcp", args[0]+"="+args[1])
			return nil
		},
	}
	cmd.AddCommand(auth)
	return cmd
}

// newConfigCmd builds `woca config list|get|set` for managing persisted
// settings outside the interactive UIs.
func newConfigCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "View or update persisted settings (stored in the woca database)",
	}
	// The --db flag is parsed at Execute time (after this constructor ran),
	// so read it off the command instead of capturing an options copy.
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
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "Show all settings (secrets masked)",
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := open(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			fmt.Print(settings.Describe(st.Load(), st.HasSecret, st.Path()))
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "get <key>",
		Short: "Show one setting",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := open(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			key := args[0]
			if name, ok := settings.SecretFor(key); ok {
				if st.HasSecret(name) {
					fmt.Println("(set, encrypted)")
				} else {
					fmt.Println("(not set)")
				}
				return nil
			}
			cfg := st.Load()
			fmt.Println(settings.KeyValue(cfg, key))
			return nil
		},
	})
	setCmd := &cobra.Command{
		Use:   "set <key> <value>",
		Short: "Update a setting (API keys are encrypted at rest)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := open(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			key, value := args[0], args[1]
			if name, ok := settings.SecretFor(key); ok {
				if err := st.SetSecret(name, value); err != nil {
					return err
				}
				fmt.Printf("%s saved (encrypted)\n", key)
				return nil
			}
			cfg := st.Load()
			if err := settings.Apply(&cfg, key, value); err != nil {
				return err
			}
			if err := st.Save(cfg); err != nil {
				return err
			}
			fmt.Printf("%s saved\n", key)
			return nil
		},
	}
	cmd.AddCommand(setCmd)
	return cmd
}
