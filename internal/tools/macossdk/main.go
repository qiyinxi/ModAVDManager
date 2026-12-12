// macossdk supplies the pinned catalogue and installed SDK validation to the macOS assembler.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"runtime"

	"modavd/internal/components"
)

func run(args []string) error {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return fmt.Errorf("macossdk requires Apple Silicon macOS")
	}
	output := json.NewEncoder(os.Stdout)
	switch {
	case len(args) == 1 && args[0] == "catalogue":
		return output.Encode(components.MacOSSDKCatalogue())
	case len(args) == 3 && args[0] == "verify":
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		validated, err := components.VerifyMacOSSDK(ctx, args[1], args[2])
		if err != nil {
			return err
		}
		return output.Encode(validated)
	default:
		return fmt.Errorf("usage: macossdk catalogue | verify SDK_DIR LICENSE_DIR")
	}
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
