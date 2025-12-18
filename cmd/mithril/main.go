package main

import (
	"context"
	"flag"
	"os"
	"os/signal"

	"github.com/Overclock-Validator/mithril/cmd/mithril/node"
	"github.com/Overclock-Validator/mithril/pkg/mlog"
	"github.com/spf13/cobra"
	"k8s.io/klog/v2"

	// Load in instruction pretty-printing
	_ "github.com/gagliardetto/solana-go/programs/system"
	_ "github.com/gagliardetto/solana-go/programs/vote"
)

var cmd = cobra.Command{
	Use:   "mithril",
	Short: "mithril Solana verifier node",
}

// === FUNCTION ANALYSIS ===
// Function Type: function
// Complexity Score: 3
// Risk Level: Low
// Status: Reviewed
//
// Summary: Initializes the CLI command structure and flag handling for the mithril application
//
// Preconditions:
// - node.Verifier and node.Catchup command objects must be properly defined
// - klog package must be available and functional
// - cobra.Command global variable cmd must be initialized
//
// Postconditions:
// - klog flags are integrated into the persistent flag set
// - Verifier and Catchup subcommands are registered with the root command
// - Application is ready to parse command line arguments
//
// State Changes:
// - Modifies cmd.PersistentFlags() by adding klog flag set
// - Modifies cmd by adding two subcommands (Verifier and Catchup)
// === END ANALYSIS ===
func init() {
	klogFlags := flag.NewFlagSet("klog", flag.ExitOnError)
	klog.InitFlags(klogFlags)
	cmd.PersistentFlags().AddGoFlagSet(klogFlags)

	cmd.AddCommand(
		&node.Verifier,
	)
	cmd.AddCommand(
		&node.Catchup,
	)
}

// === FUNCTION ANALYSIS ===
// Function Type: function
// Complexity Score: 4
// Risk Level: Medium
// Status: Reviewed
//
// Summary: Main entry point that sets up signal handling and executes the cobra command with context cancellation
//
// Preconditions:
// - cmd (cobra.Command) must be properly initialized with subcommands
// - mlog.Log must be available for logging
// - Operating system must support interrupt signals
//
// Postconditions:
// - Application logs startup message
// - Signal context is established for graceful shutdown
// - Cobra command execution is triggered with proper error handling
// - Process exits on command completion or error
//
// State Changes:
// - Creates signal notification context that gets cancelled on OS interrupt
// - Logs application startup information
// - Executes cobra command which may modify global application state
// === END ANALYSIS ===
func main() {
	mlog.Log.Infof("mithril verifying node\n")
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	cobra.CheckErr(cmd.ExecuteContext(ctx))
}
