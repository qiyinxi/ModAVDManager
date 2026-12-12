// Copyright 2026 jinghero. SPDX-License-Identifier: AGPL-3.0-or-later
package adb

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

func TestOpenBinaryShellSelectsLocalTransport(t *testing.T) {
	for _, serial := range []string{"emulator-21030", "127.0.0.1:21031"} {
		t.Run(serial, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			reply := make(chan error, 1)
			go func() {
				conn, err := ln.Accept()
				if err != nil {
					reply <- err
					return
				}
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(2 * time.Second))
				for _, want := range []string{"host:transport:" + serial, "shell,v2,raw:echo test"} {
					got, err := readHexPrefixed(conn)
					if err != nil || got != want {
						reply <- fmt.Errorf("request %q, want %q: %v", got, want, err)
						return
					}
					if _, err := io.WriteString(conn, "OKAY"); err != nil {
						reply <- err
						return
					}
				}
				reply <- nil
			}()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			shell, err := OpenBinaryShell(ctx, ln.Addr().(*net.TCPAddr).Port, serial, "echo test")
			if err != nil {
				t.Fatal(err)
			}
			defer shell.Close()
			if err := <-reply; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBinaryShellRequiresExitStatus(t *testing.T) {
	frame := func(id byte, body []byte) []byte {
		h := make([]byte, 5)
		h[0] = id
		binary.LittleEndian.PutUint32(h[1:], uint32(len(body)))
		return append(h, body...)
	}
	data := []byte{0, 10, 13, 26, 255}
	for _, tc := range []struct {
		name    string
		tail    []byte
		success bool
	}{
		{"success", frame(3, []byte{0}), true}, {"remote failure", frame(3, []byte{1}), false},
		{"disconnected", nil, false}, {"truncated exit", frame(3, []byte{0})[:5], false}, {"truncated stderr", frame(2, []byte{1})[:5], false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local, remote := net.Pipe()
			defer local.Close()
			go func() { defer remote.Close(); remote.Write(append(frame(1, data), tc.tail...)) }()
			got, err := io.ReadAll(&BinaryShell{conn: local})
			if (err == nil) != tc.success || !bytes.Equal(got, data) {
				t.Fatalf("read %x, err=%v", got, err)
			}
		})
	}
}
