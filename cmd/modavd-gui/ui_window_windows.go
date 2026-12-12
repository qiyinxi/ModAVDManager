//go:build windows

package main

import "modavd/internal/uiwindow"

func runUIWindow(args []string) int { return uiwindow.Run(args) }
