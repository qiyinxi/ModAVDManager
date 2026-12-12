// macosproxyd prepares the two guest executables in a disposable Manager source tree.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"modavd/internal/guest"
)

const payloadDir = "internal/guest/proxyd"

type payload struct {
	Filename string `json:"filename"`
	Machine  uint16 `json:"machine"`
	Bytes    int    `json:"bytes"`
	SHA256   string `json:"sha256"`
}

func build() error {
	if _, err := os.Stat(filepath.Join(payloadDir, "README.md")); err != nil {
		return fmt.Errorf("run from the root of a Manager build snapshot: %w", err)
	}
	stage, err := os.MkdirTemp(filepath.Dir(payloadDir), ".macos-proxyd-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)

	receipts := make(map[string]payload, 2)
	for _, abi := range []string{"x86_64", "arm64-v8a"} {
		target, err := guest.ProxyDaemonBuildTarget(abi)
		if err != nil {
			return err
		}
		output := filepath.Join(stage, target.Filename)
		goTool := filepath.Join(runtime.GOROOT(), "bin", "go")
		cmd := exec.Command(goTool, "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w", "-o", output, "./cmd/modavd-proxyd")
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+target.GoArch, "CGO_ENABLED=0", "GOAMD64=v1", "GOARM64=v8.0")
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("build guest proxy for %s: %w", abi, err)
		}
		binary, err := os.ReadFile(output)
		if err != nil {
			return err
		}
		if err := target.Validate(binary); err != nil {
			return fmt.Errorf("verify guest proxy for %s: %w", abi, err)
		}
		digest := sha256.Sum256(binary)
		receipts[abi] = payload{Filename: target.Filename, Machine: uint16(target.Machine), Bytes: len(binary), SHA256: hex.EncodeToString(digest[:])}
	}
	for _, entry := range receipts {
		if err := os.Rename(filepath.Join(stage, entry.Filename), filepath.Join(payloadDir, entry.Filename)); err != nil {
			return err
		}
	}
	return json.NewEncoder(os.Stdout).Encode(receipts)
}

func main() {
	if err := build(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
